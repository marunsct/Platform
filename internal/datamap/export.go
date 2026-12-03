// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/version"
)

// Export of an organisation's rows in an app's own database (ADR 0012 §4.9, package W10), beside Matura's own tenant
// export (spec §14.1), which says only where an app keeps data. The engine reads each mapped table with the same
// organisation condition as a count and writes one file per table, one JSON object per line, columns in the table's
// own order. Columns the map marks `secret` are never read: they are not in the statement, whatever the login may
// see. A manifest.json beside the files names, per table, the rows, the bytes and a SHA-256 of the file.
//
// It reads in one REPEATABLE READ READ ONLY transaction with the map's session settings, so the files agree with each
// other and, where the app has row-level security, the database itself shows only the organisation's rows.

// Export constants.
const (
	// ExportFormat names the manifest's shape.
	ExportFormat = "matura.app-export/v1"
	// ExportManifestFile is the manifest's name in the export.
	ExportManifestFile = "manifest.json"
	// DefaultExportMaxBytes is the size an export may have, as the tenant export's (spec §14.1: 64 MiB).
	DefaultExportMaxBytes int64 = 64 << 20
	// DefaultExportStatementTimeout bounds one table's read: longer than a count's, since it moves the rows.
	DefaultExportStatementTimeout = 5 * time.Minute
)

// ExportTable is one file of an export.
type ExportTable struct {
	Table   string   `json:"table"`
	File    string   `json:"file"`
	Columns []string `json:"columns"`
	// LeftOut are the columns the map marks secret: never read, never in the file.
	LeftOut []string `json:"left_out,omitempty"`
	Rows    int64    `json:"rows"`
	Bytes   int64    `json:"bytes"`
	SHA256  string   `json:"sha256"`
}

// ExportSkipped is a mapped table that is not in the export, and why.
type ExportSkipped struct {
	Table  string `json:"table"`
	Reason string `json:"reason"`
}

// ExportManifest is the manifest of one export: names, counts and hashes, never a row.
type ExportManifest struct {
	Format      string          `json:"format"`
	App         string          `json:"app,omitempty"`
	Service     string          `json:"service,omitempty"`
	TenantID    string          `json:"tenant_id"`
	MapHash     string          `json:"map_hash"`
	Engine      string          `json:"engine"`
	GeneratedAt time.Time       `json:"generated_at"`
	Tables      []ExportTable   `json:"tables"`
	Skipped     []ExportSkipped `json:"skipped,omitempty"`
	Totals      ExportTotals    `json:"totals"`
	// Link is set instead of files when the app deletes its own data and has an export of its own: the engine writes
	// no file and reads nothing, and the person is sent there.
	Link string `json:"link,omitempty"`
}

// ExportTotals add up the files.
type ExportTotals struct {
	Tables int   `json:"tables"`
	Rows   int64 `json:"rows"`
	Bytes  int64 `json:"bytes"`
}

// ExportOptions are an export's settings.
type ExportOptions struct {
	Options
	// MaxBytes is the most the files may hold together; zero means DefaultExportMaxBytes.
	MaxBytes int64
	// Even exports the tables although the map links to the app's own export.
	Even bool
}

// ExportSink opens the file of an export. The engine writes it, closes it and never opens two at once.
type ExportSink func(name string) (io.WriteCloser, error)

// ExportTooLargeError ends an export that would pass the size cap. Nothing it wrote is complete: the caller discards
// the files.
type ExportTooLargeError struct {
	Table    string
	MaxBytes int64
}

func (e *ExportTooLargeError) Error() string {
	return fmt.Sprintf("the export is larger than %d bytes (reached in %s)", e.MaxBytes, e.Table)
}

// ExportLoginError says the login cannot read columns the export needs; it names tables and columns only.
type ExportLoginError struct{ Missing map[string][]string }

func (e *ExportLoginError) Error() string {
	var parts []string
	for _, t := range slices.Sorted(maps.Keys(e.Missing)) {
		parts = append(parts, t+" ("+strings.Join(e.Missing[t], ", ")+")")
	}
	return "the export login cannot read: " + strings.Join(parts, "; ") + " (matura data grants --purpose export)"
}

// ExportLink is the address of the app's own export when the map says the app deletes its own data and has one, and
// the engine would not write files; empty otherwise.
func (m Map) ExportLink() string {
	if m.Delete.By == ByApp {
		return m.AppExport
	}
	return ""
}

// exportPlan is what one table's export reads.
type exportPlan struct {
	t       PlanTable
	columns []string
	left    []string
	order   []string
}

// exportTables chooses what to read: per table of the plan its columns (the table's own order, without the secret
// ones) and the key to order by when the login may read it; it refuses a login that cannot read a column.
func (p *Plan) exportTables() (read []exportPlan, skipped []ExportSkipped, err error) {
	missing := map[string][]string{}
	for _, t := range p.Tables {
		if t.entry.Export != nil && !*t.entry.Export {
			reason := t.entry.Reason
			if reason == "" {
				reason = "the map leaves it out of exports"
			}
			skipped = append(skipped, ExportSkipped{Table: t.Name, Reason: reason})
			continue
		}
		r := p.cat.relations[t.Name]
		if r == nil || !t.ok {
			return nil, nil, fmt.Errorf("datamap: %s did not compile", t.Name)
		}
		secret := t.entry.Secret
		nums := make([]int16, 0, len(r.byNum))
		for n := range r.byNum {
			nums = append(nums, n)
		}
		slices.Sort(nums)
		ep := exportPlan{t: t}
		for _, n := range nums {
			c := r.byNum[n]
			switch {
			case slices.Contains(secret, c.name):
				ep.left = append(ep.left, c.name)
			case c.name == exportRowAlias:
				return nil, nil, fmt.Errorf("datamap: %s has a column named %s, which the export uses", t.Name, c.name)
			case !c.canRead:
				missing[t.Name] = append(missing[t.Name], c.name)
			default:
				ep.columns = append(ep.columns, c.name)
			}
		}
		ordered := len(t.Key) > 0
		for _, k := range t.Key {
			if c := r.column(k); c == nil || !c.canRead || slices.Contains(secret, k) {
				ordered = false
			}
		}
		if ordered {
			ep.order = t.Key
		}
		read = append(read, ep)
	}
	if len(missing) > 0 {
		return nil, nil, &ExportLoginError{Missing: missing}
	}
	return read, skipped, nil
}

// fileName makes a file's name from a table's: letters, digits, dot, dash and underscore only, never starting with a
// dot, and unique within the export.
func fileName(table string, used map[string]bool) string {
	var b strings.Builder
	for _, r := range table {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	base := strings.TrimLeft(b.String(), ".")
	if base == "" {
		base = "table"
	}
	name := base + ".ndjson"
	for i := 2; used[name]; i++ {
		name = fmt.Sprintf("%s-%d.ndjson", base, i)
	}
	used[name] = true
	return name
}

// countingWriter hashes and counts what is written, and stops at the size cap.
type countingWriter struct {
	w     io.Writer
	h     hash.Hash
	n     int64
	total *int64
	limit int64
	table string
}

func (c *countingWriter) Write(b []byte) (int, error) {
	if *c.total+int64(len(b)) > c.limit {
		return 0, &ExportTooLargeError{Table: c.table, MaxBytes: c.limit}
	}
	n, err := c.w.Write(b)
	c.h.Write(b[:n])
	c.n += int64(n)
	*c.total += int64(n)
	return n, err
}

// Export writes the organisation's rows of the mapped tables to the sink and returns the manifest (which it also
// writes, as ExportManifestFile). The plan must have been compiled with LoginExport; an error ends the export and
// leaves the files incomplete: the caller discards them.
func (p *Plan) Export(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o ExportOptions, sink ExportSink) (
	ExportManifest, error) {
	man := ExportManifest{Format: ExportFormat, App: p.App, Service: p.Service, TenantID: tenant.String(),
		MapHash: p.Hash, Engine: version.Get().Version, GeneratedAt: time.Now().UTC(), Tables: []ExportTable{}}
	if link := p.m.ExportLink(); link != "" && !o.Even {
		man.Link = link
		return man, nil
	}
	if !p.CanCount() {
		return man, errors.New("datamap: the plan has findings that stop counting")
	}
	read, skipped, err := p.exportTables()
	if err != nil {
		return man, err
	}
	man.Skipped = skipped
	limit := o.MaxBytes
	if limit <= 0 {
		limit = DefaultExportMaxBytes
	}
	if o.StatementTimeout <= 0 {
		o.StatementTimeout = DefaultExportStatementTimeout
	}
	id := tenant.String()
	tx, err := p.begin(ctx, c, id, o.Options, pgx.ReadOnly)
	if err != nil {
		return man, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	used := map[string]bool{ExportManifestFile: true}
	var total int64
	for _, ep := range read {
		et := ExportTable{Table: ep.t.Name, File: fileName(ep.t.Name, used), Columns: ep.columns, LeftOut: ep.left}
		if len(ep.columns) == 0 {
			return man, fmt.Errorf("datamap: %s has no column to export", ep.t.Name)
		}
		s := exportStmt(ep.t.chain, p.m.Tenant.Type, ep.columns, ep.order)
		w, err := sink(et.File)
		if err != nil {
			return man, err
		}
		h := sha256.New()
		cw := &countingWriter{w: w, h: h, total: &total, limit: limit, table: ep.t.Name}
		err = copyRows(ctx, tx, s, id, cw, &et.Rows)
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return man, err
		}
		et.Bytes, et.SHA256 = cw.n, "sha256:"+hex.EncodeToString(h.Sum(nil))
		man.Tables = append(man.Tables, et)
		man.Totals.Rows += et.Rows
		man.Totals.Bytes += et.Bytes
	}
	man.Totals.Tables = len(man.Tables)
	mw, err := sink(ExportManifestFile)
	if err != nil {
		return man, err
	}
	enc := json.NewEncoder(mw)
	enc.SetIndent("", "  ")
	err = enc.Encode(man)
	if cerr := mw.Close(); err == nil {
		err = cerr
	}
	return man, err
}

// copyRows writes a statement's rows, one line each.
func copyRows(ctx context.Context, tx pgx.Tx, s stmt, tenant string, w io.Writer, rows *int64) error {
	rs, err := tx.Query(ctx, s.SQL, s.values(tenant)...)
	if err != nil {
		return err
	}
	defer rs.Close()
	for rs.Next() {
		var line string
		if err := rs.Scan(&line); err != nil {
			return err
		}
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			return err
		}
		*rows++
	}
	return rs.Err()
}
