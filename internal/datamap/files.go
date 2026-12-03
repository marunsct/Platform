// SPDX-License-Identifier: Apache-2.0

package datamap

// The folders and files an app keeps on disk (ADR 0012 §3.5, package W8). Only the agent (`matura data agent`) reaches
// them: it is told where each declared root is on its own disk, removes the organisation's entries inside that root
// before the rows that name them go, and nothing outside the root is ever opened. The names come from rows of the app's
// database, so every name passes a rule that no path can pass, and every operation goes through os.Root, which refuses
// a path that leaves the root (a ".." or a symbolic link that points out).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// folderNameRE is the rule a name from a row must pass to be removed: letters, digits, _ and -, 1 to 128 of them. It
// holds no dot, no separator and no drive or volume mark, so no value is a path, whatever the platform.
var folderNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ValidFolderName says whether a value from a row may name a folder or file the agent removes.
func ValidFolderName(s string) bool { return folderNameRE.MatchString(s) }

// maxFolderNames bounds the names of one root read in one run.
const maxFolderNames = 5_000_000

// Errors of the files part of a deletion.
var (
	// ErrRootMissing: the map declares a root that the agent was not told the place of.
	ErrRootMissing = errors.New("datamap: the map declares a files root that has no place on this disk")
	// ErrFilesFailed: the disk refused to remove something; the rows are not deleted, so that the names that lead to it
	// stay.
	ErrFilesFailed = errors.New("datamap: a folder or file could not be removed")
	// ErrFilesColumn: the column that names the folders or files carries no primary key or unique index of its own, so
	// a row of this organisation could hold the name of another organisation's folder. Nothing is removed.
	ErrFilesColumn = errors.New("datamap: the column that names the folders is not unique")
)

// FilesRoot is a place on the agent's own disk where one declared root lives. It holds the directory open, and nothing
// it removes can be outside it.
type FilesRoot struct {
	Name string
	root *os.Root
}

// OpenFilesRoot opens the directory a root is mounted at. The path must be absolute and name an existing directory
// that is not the top of the file system.
func OpenFilesRoot(name, dir string) (*FilesRoot, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("the place of root %q must be an absolute path", name)
	}
	dir = filepath.Clean(dir)
	if dir == string(filepath.Separator) || dir == filepath.VolumeName(dir)+string(filepath.Separator) {
		return nil, fmt.Errorf("the place of root %q is the top of the file system", name)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("the place of root %q cannot be opened: %w", name, err)
	}
	return &FilesRoot{Name: name, root: r}, nil
}

// Close lets go of the directory.
func (r *FilesRoot) Close() error { return r.root.Close() }

// Outcome of removing one entry.
type Outcome int

// Outcomes.
const (
	Absent  Outcome = iota // there is no such entry: nothing to do
	Removed                // removed
	Skipped                // refused by a rule: a name outside the name rule, a symbolic link, an entry of the wrong kind
	Failed                 // the disk refused
)

// Remove removes the entry called name inside the root: a folder with everything in it (dir) or a single file. A name
// outside the name rule, a symbolic link in the entry's place, and an entry of the other kind are skipped, never
// followed. Links inside a removed folder are removed as links, whatever they point to.
func (r *FilesRoot) Remove(name string, dir bool) (Outcome, error) {
	if !ValidFolderName(name) {
		return Skipped, errors.New("the name is outside the rule")
	}
	fi, err := r.root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Absent, nil
	case err != nil:
		return Failed, err
	case fi.Mode()&fs.ModeSymlink != 0:
		return Skipped, errors.New("the entry is a symbolic link")
	case dir && !fi.IsDir():
		return Skipped, errors.New("the entry is not a folder")
	case !dir && !fi.Mode().IsRegular():
		return Skipped, errors.New("the entry is not a file")
	}
	if dir {
		err = r.root.RemoveAll(name)
	} else {
		err = r.root.Remove(name)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Failed, err
	}
	return Removed, nil
}

// FolderNames are the values of a `files` entry's column in the organisation's rows that a deletion removes, once each.
// The column needs SELECT for the login (Plan.Grants adds it to a delete login's).
//
// The column must carry a primary key or a unique index of its own (ErrFilesColumn). The names are read from the
// organisation's rows, but a value is whatever the app wrote there: were two rows allowed the same value, a row of this
// organisation could name the folder of another's, and removing "this organisation's folders" would remove it. With a
// unique column a name belongs to one row, and so to one organisation.
func (p *Plan) FolderNames(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, f File, o Options) ([]string, error) {
	i, err := p.filesColumn(f)
	if err != nil {
		return nil, err
	}
	pt := p.Tables[i]
	s := folderStmt(pt.chain, p.m.Tenant.Type, pt.entry.Keep, f.Column)
	tx, err := p.begin(ctx, c, tenant.String(), o, pgx.ReadOnly)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	rows, err := tx.Query(ctx, s.SQL, s.values(tenant.String())...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if out = append(out, v); len(out) > maxFolderNames {
			return nil, fmt.Errorf("datamap: files root %q: more than %d names", f.Root, maxFolderNames)
		}
	}
	return out, rows.Err()
}

// filesColumn checks a `files` entry that takes its names from rows against the catalogue, and returns the index of
// its table in the plan: the table can be counted, the column exists, the login may read it, and it is unique.
func (p *Plan) filesColumn(f File) (int, error) {
	i := slices.IndexFunc(p.Tables, func(t PlanTable) bool { return t.Name == f.Table })
	if i < 0 || !p.Tables[i].ok {
		return 0, fmt.Errorf("datamap: files root %q names a table that the plan cannot count", f.Root)
	}
	r := p.cat.relations[f.Table]
	col := r.column(f.Column)
	switch {
	case col == nil:
		return 0, fmt.Errorf("datamap: files root %q: the table %s has no column %s", f.Root, f.Table, f.Column)
	case !col.canRead && !p.Who.Superuser:
		return 0, fmt.Errorf("datamap: files root %q: the login may not read %s.%s (matura data grants adds it)",
			f.Root, f.Table, f.Column)
	case !r.uniqueOn(col.num):
		return 0, fmt.Errorf("%w: files root %q: %s.%s carries no primary key or unique index of its own, so a row "+
			"of one organisation could name another's folder", ErrFilesColumn, f.Root, f.Table, f.Column)
	}
	return i, nil
}

// RemoveFiles removes the organisation's folders and files of every `files` entry of the map, each inside the place the
// agent was given for its root (roots, by name), before the rows go. With dry set it counts what it would remove and
// removes nothing. A root with no place is refused before anything is removed (ErrRootMissing). Entries a rule
// skips are reported and left, since no value from a row may name anything else; entries the disk refuses stop the
// run (ErrFilesFailed), so that the rows that name the rest are not deleted yet. Removing what is already gone is no
// error: the run can be repeated.
func (p *Plan) RemoveFiles(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, roots map[string]*FilesRoot, dry bool,
	o Options) ([]FileReport, error) {
	files := p.m.Files
	for _, f := range files {
		if roots[f.Root] == nil {
			return nil, fmt.Errorf("%w: %s", ErrRootMissing, f.Root)
		}
	}
	// every entry is checked before the first folder of any root goes (ErrFilesColumn)
	for _, f := range files {
		if f.Layout != "folder-per-tenant" {
			if _, err := p.filesColumn(f); err != nil {
				return nil, err
			}
		}
	}
	var out []FileReport
	var failed []string
	for _, f := range files {
		rep := FileReport{Root: f.Root}
		var names []string
		dir := f.Layout != "file-per-row"
		if f.Layout == "folder-per-tenant" {
			names = []string{tenant.String()}
		} else {
			var err error
			if names, err = p.FolderNames(ctx, c, tenant, f, o); err != nil {
				return out, err
			}
		}
		for _, n := range names {
			if err := ctx.Err(); err != nil {
				return append(out, rep), err
			}
			if dry {
				if ValidFolderName(n) {
					if _, err := roots[f.Root].root.Lstat(n); err == nil {
						rep.Found++
					}
				} else {
					rep.Found++
					rep.Skipped++
				}
				continue
			}
			res, _ := roots[f.Root].Remove(n, dir)
			switch res {
			case Removed:
				rep.Found++
				rep.Deleted++
			case Skipped:
				rep.Found++
				rep.Skipped++
			case Failed:
				rep.Found++
				rep.Failed++
			}
		}
		out = append(out, rep)
		if rep.Failed > 0 {
			failed = append(failed, f.Root)
		}
	}
	if len(failed) > 0 {
		return out, fmt.Errorf("%w: %s", ErrFilesFailed, strings.Join(failed, ", "))
	}
	return out, nil
}
