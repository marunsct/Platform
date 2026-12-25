// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// matura audit: checking a copy of the audit log without asking the server, whose database may be the one in doubt
// (docs/user-guide/operators.md, "How to show the audit log was not rewritten").

const auditUsage = `usage: matura audit <command> [flags]

commands:
  verify   check exported audit logs, or what an audit sink stored, without asking maturad
  head     print where an audit log stands now, one line per log, to keep on another computer

Run 'matura audit <command> -h' for its flags.
`

const auditVerifyUsage = `usage: matura audit verify <file>... [--heads FILE] [--against OLDER_FILE] [--json]

Checks files of audit events, one event per line: exports, or the batches an audit sink received. Several files are
read in the order given; - is standard input. Nothing is sent anywhere.

Exit status: 0 the logs hold, 1 a file cannot be read or nothing could be compared, 2 wrong use, 3 a log does not hold.

`

const auditHeadUsage = `usage: matura audit head --tenant ID_OR_SLUG | --installation | --all

Prints "<time> <organisation id, or installation> <position> <hash>" for each log. Run it from another computer on a
timer and add the lines to a file there: matura audit verify --heads reads it. --installation and --all are for
operators; an operator token needs the scope audit:read, and tenants:read for --all or a slug.

Exit status: 0 printed, 1 maturad could not be asked, 2 wrong use, 3 maturad's own check finds a log broken.

`

const (
	installationLog = "installation"
	maxAuditLine    = 8 << 20
	maxAuditChains  = 10_000
	// auditRepeats is how far back an event may come again: a sink delivers at least once, in batches of up to 100
	auditRepeats = 256
	// headClockSkew is how far the clock of the computer that takes heads may be from maturad's
	headClockSkew = 10 * time.Minute

	exitAuditBroken = 3
)

var noHash = strings.Repeat("0", 64) // what the first event of a log follows

func auditCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, auditUsage)
		return 2
	}
	switch args[0] {
	case "verify":
		return auditVerifyCmd(args[1:], stdin, stdout, stderr)
	case "head":
		return auditHeadCmd(args[1:], stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, auditUsage)
		return 0
	}
	fmt.Fprintf(stderr, "matura audit: unknown command %q\n\n%s", args[0], auditUsage)
	return 2
}

// --- verify ---------------------------------------------------------------------------------------------------------

type auditBreak struct {
	Seq    int64  `json:"seq"`
	Reason string `json:"reason"`
}

// auditCompared is what a log was compared with outside the file: heads (counted by the lines of their file), or the
// events of an older copy.
type auditCompared struct {
	Agree  int64 `json:"agree"`
	Before int64 `json:"before"` // about events before the first one here
	After  int64 `json:"after"`  // about events after the last one here
}

// auditLog is one organisation's log, or the installation's, as far as it was read.
type auditLog struct {
	Log      string         `json:"log"` // the organisation's id, or "installation"
	Holds    bool           `json:"holds"`
	First    int64          `json:"first_seq"`
	Last     int64          `json:"last_seq"`
	Events   int64          `json:"events"`
	Redacted int64          `json:"redacted"` // shown with a pseudonym: only their place was checked
	Repeated int64          `json:"repeated"` // delivered more than once, the same each time
	Break    *auditBreak    `json:"break"`
	Heads    *auditCompared `json:"heads,omitempty"`
	Against  *auditCompared `json:"against,omitempty"`
	// ComparedTo is the last event that a head or the older copy agrees with, 0 for none; the one before First is known
	// by the hash that First names. Unproven counts the events
	// before it that this says nothing about.
	ComparedTo int64 `json:"compared_to"`
	Unproven   int64 `json:"unproven"`

	hashes   []string // of the last events, the newest at the end
	lastTime time.Time
	// The hash of an event with a pseudonym cannot be computed here, so nothing ties it to the hash it names as the
	// one before. A head therefore speaks for the events back to the nearest such event, and no further: open counts
	// those since then, lost those before it that no head spoke for.
	open, lost int64
	heads      []auditHeadLine
	older      *olderLog
}

// olderLog is the hashes of a log in an older copy: 32 bytes an event, a small part of the file they are from.
type olderLog struct {
	first  int64
	hashes [][32]byte
}

func (o *olderLog) at(seq int64) (string, bool) {
	if o == nil || seq < o.first || seq-o.first >= int64(len(o.hashes)) {
		return "", false
	}
	return hex.EncodeToString(o.hashes[seq-o.first][:]), true
}

// auditHeadLine is where a log stood at a time. Lines that say the same are one, with the time of the first.
type auditHeadLine struct {
	time  time.Time
	seq   int64
	hash  string
	lines int64
}

type auditVerifier struct {
	logs   map[string]*auditLog
	order  []*auditLog
	cut    string // the file that ends in the middle of an event
	heads  map[string][]auditHeadLine
	older  map[string]*olderLog
	record bool // keep the hashes, for the older copy
}

func (v *auditVerifier) broken() bool {
	return v.cut != "" || slices.ContainsFunc(v.order, func(l *auditLog) bool { return l.Break != nil })
}

func auditVerifyCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura audit verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	heads := fs.String("heads", "", "heads kept outside the installation, as matura audit head prints them")
	against := fs.String("against", "", "an older copy of the same logs, kept outside the installation")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Usage = func() {
		fmt.Fprint(stderr, auditVerifyUsage)
		fs.PrintDefaults()
	}
	var files []string // flags may come before, between and after them
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return parseStatus(err)
		}
		if fs.NArg() == 0 {
			break
		}
		files = append(files, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(files) == 0 {
		fs.Usage()
		return 2
	}
	inputs := 0
	for _, f := range append(slices.Clone(files), *heads, *against) {
		if f == "-" {
			inputs++
		}
	}
	if inputs > 1 {
		fmt.Fprintln(stderr, "matura audit verify: only one file can be standard input")
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "matura audit verify: %v\n", err)
		return 1
	}

	v := &auditVerifier{logs: map[string]*auditLog{}}
	if *heads != "" {
		err := withInput(*heads, stdin, func(r io.Reader) (err error) {
			v.heads, err = readHeads(r)
			return err
		})
		if err != nil {
			return fail(fmt.Errorf("--heads: %w", err))
		}
	}
	if *against != "" {
		older := &auditVerifier{logs: map[string]*auditLog{}, record: true}
		if err := older.read([]string{*against}, stdin); err != nil {
			return fail(fmt.Errorf("--against: %w", err))
		}
		if older.broken() {
			fmt.Fprintln(stdout, "The older copy itself does not hold, so nothing was compared with it:")
			older.print(stdout)
			return exitAuditBroken
		}
		v.older = map[string]*olderLog{}
		for name, l := range older.logs {
			v.older[name] = l.older
		}
	}
	readErr := v.read(files, stdin)
	if readErr != nil && !v.broken() {
		return fail(readErr)
	}
	v.finish()
	if *asJSON {
		writeIndented(stdout, map[string]any{"holds": !v.broken(), "cut_file": v.cut, "logs": v.order})
	} else {
		v.print(stdout)
	}
	if readErr != nil {
		_ = fail(readErr)
	}
	if v.broken() {
		return exitAuditBroken
	}
	// asked to compare and unable to is no success: a timer whose file of heads is of something else would look fine
	compared := func(of func(*auditLog) *auditCompared) bool {
		return slices.ContainsFunc(v.order, func(l *auditLog) bool { c := of(l); return c != nil && c.Agree > 0 })
	}
	if *heads != "" && !compared(func(l *auditLog) *auditCompared { return l.Heads }) {
		return fail(errors.New("--heads: none of the heads is about an event in these files, so nothing was compared"))
	}
	if *against != "" && !compared(func(l *auditLog) *auditCompared { return l.Against }) {
		return fail(errors.New("--against: the older copy has no event of these files, so nothing was compared"))
	}
	return 0
}

// withInput opens a file, or standard input for "-", for fn.
func withInput(name string, stdin io.Reader, fn func(io.Reader) error) error {
	if name == "-" {
		if err := fn(stdin); err != nil {
			return fmt.Errorf("standard input: %w", err)
		}
		return nil
	}
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := fn(f); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// eachLine calls fn with every line that is not blank. cut says that the last one has no line end.
func eachLine(r io.Reader, fn func(line []byte) error) (cut bool, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxAuditLine)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			cut = true
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	n := 0
	for sc.Scan() {
		n++
		line := bytes.TrimSpace(sc.Bytes())
		if cut {
			return len(line) > 0, nil
		}
		if len(line) == 0 {
			continue
		}
		if err := fn(line); err != nil {
			return false, fmt.Errorf("line %d: %w", n, err)
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		return false, fmt.Errorf("line %d is longer than %d MiB, which no audit event is", n+1, maxAuditLine>>20)
	}
	return false, sc.Err()
}

func (v *auditVerifier) read(files []string, stdin io.Reader) error {
	for _, name := range files {
		err := withInput(name, stdin, func(r io.Reader) error {
			cut, err := eachLine(r, v.line)
			if cut {
				v.cut = name
			}
			return err
		})
		if err != nil || v.cut != "" {
			return err
		}
	}
	if len(v.order) == 0 {
		return errors.New("no audit events to check")
	}
	return nil
}

func (v *auditVerifier) line(raw []byte) error {
	e, err := parseAuditEvent(raw)
	if err != nil {
		return err
	}
	name := installationLog
	if e.TenantID != nil {
		name = e.TenantID.String()
	}
	l := v.logs[name]
	if l == nil {
		if len(v.logs) == maxAuditChains {
			return fmt.Errorf("more than %s logs: this is not one installation's export", grouped(maxAuditChains))
		}
		l = &auditLog{Log: name, First: e.Seq, heads: v.heads[name], older: v.older[name]}
		if v.heads != nil {
			l.Heads = &auditCompared{}
		}
		if v.older != nil {
			l.Against = &auditCompared{}
		}
		if v.record {
			l.older = &olderLog{first: e.Seq}
		}
		v.logs[name], v.order = l, append(v.order, l)
	}
	if l.Break == nil {
		l.add(e, v.record)
	}
	return nil
}

// auditFields are the names an event's line may have, and those of its actor and of how it was made.
var auditFields = map[string][]string{
	"": {"id", "tenant_id", "seq", "time", "actor", "action", "target", "request_id", "ip", "user_agent", "data",
		"prev_hash", "hash", "redacted"},
	"actor":     {"kind", "id", "email", "on_behalf_of", "via"},
	"actor.via": {"kind", "conversation", "action"},
}

// parseAuditEvent reads a line. What the hash would not cover is refused, so that nobody reads it as checked: a field
// that is not known here, or one that is there twice.
func parseAuditEvent(raw []byte) (e store.AuditEvent, err error) {
	if json.Unmarshal(raw, &e) != nil || e.Seq < 1 || e.Time.IsZero() || e.Action == "" || !isHash(e.Hash) || !isHash(e.PrevHash) {
		return e, errors.New("is not an audit event as Matura exports it")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	return e, checkNames(dec, "", true)
}

// checkNames reads one value. path is where it is; known, that the names there are Matura's and not free data.
func checkNames(dec *json.Decoder, path string, known bool) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	switch t {
	case json.Delim('['):
		for dec.More() {
			if err := checkNames(dec, path, false); err != nil {
				return err
			}
		}
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return err
			}
			name, _ := t.(string)
			if seen[name] {
				return fmt.Errorf("has the field %q twice", printable(name))
			}
			seen[name] = true
			if known && !slices.Contains(auditFields[path], name) {
				return fmt.Errorf("has the field %q, which this matura does not know: use the matura of the "+
					"installation's version, and if it says the same, the field was added to the file", printable(name))
			}
			at := name
			if path != "" {
				at = path + "." + name
			}
			_, inner := auditFields[at]
			if err := checkNames(dec, at, known && inner); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token() // the closing bracket
	return err
}

func isHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && strings.ToLower(s) == s
}

func (l *auditLog) fail(seq int64, format string, args ...any) {
	l.Break = &auditBreak{Seq: seq, Reason: fmt.Sprintf(format, args...)}
}

// add checks an event as maturad's own check does (store.VerifyAuditFrom): its position, its link, its hash.
func (l *auditLog) add(e store.AuditEvent, record bool) {
	if l.Events > 0 && e.Seq <= l.Last {
		l.repeat(e)
		return
	}
	switch {
	case l.Events == 0 && e.Seq == 1 && e.PrevHash != noHash:
		l.fail(1, "event 1 does not start the log: it names an event before it")
	case l.Events > 0 && e.Seq == l.Last+2:
		l.fail(l.Last+1, "event %s is missing", grouped(l.Last+1))
	case l.Events > 0 && e.Seq > l.Last+1:
		l.fail(l.Last+1, "events %s to %s are missing", grouped(l.Last+1), grouped(e.Seq-1))
	case l.Events > 0 && e.PrevHash != l.hashes[len(l.hashes)-1]:
		l.fail(e.Seq, "event %s does not follow %s", grouped(e.Seq), grouped(l.Last))
	}
	if l.Break == nil && !e.Redacted {
		l.contents(e)
	}
	if l.Break != nil {
		return
	}
	if l.Events == 0 { // what is known of the event before the first one here is the hash the first one names
		l.compare(e.Seq-1, e.PrevHash)
		if l.Break != nil {
			return
		}
	}
	l.Events++
	l.Last, l.lastTime = e.Seq, e.Time
	if e.Redacted {
		l.Redacted++
		l.lost, l.open = l.lost+l.open, 0
	} else {
		l.open++
	}
	if len(l.hashes) == auditRepeats {
		l.hashes = append(l.hashes[:0], l.hashes[1:]...)
	}
	l.hashes = append(l.hashes, e.Hash)
	if record {
		var h [32]byte
		_, _ = hex.Decode(h[:], []byte(e.Hash)) // parseAuditEvent has checked it
		l.older.hashes = append(l.older.hashes, h)
		return
	}
	l.compare(e.Seq, e.Hash)
}

// contents checks that an event's hash is what its fields give.
func (l *auditLog) contents(e store.AuditEvent) {
	if h, err := e.ComputeHash(); err != nil || h != e.Hash {
		l.fail(e.Seq, "event %s: its hash is not what its fields give", grouped(e.Seq))
	}
}

// repeat takes an event that came before, as a sink's receiver may store it.
func (l *auditLog) repeat(e store.AuditEvent) {
	back := l.Last - e.Seq
	switch {
	case back >= int64(len(l.hashes)):
		l.fail(e.Seq, "event %s comes after event %s: give the files oldest first, each going on where the one before ends",
			grouped(e.Seq), grouped(l.Last))
		return
	case l.hashes[int64(len(l.hashes))-1-back] != e.Hash:
		l.fail(e.Seq, "event %s is there twice, with different hashes", grouped(e.Seq))
		return
	}
	if !e.Redacted {
		l.contents(e)
	}
	l.Repeated++
}

// compare holds the hash at a position against the heads and the older copy.
func (l *auditLog) compare(seq int64, hash string) {
	agreed := false
	for ; len(l.heads) > 0 && l.heads[0].seq <= seq; l.heads = l.heads[1:] {
		h := l.heads[0]
		if h.seq < seq || seq == 0 { // position 0 is a log with no event yet
			l.Heads.Before += h.lines
			continue
		}
		if h.hash != hash {
			l.fail(seq, "head recorded on %s at %s says %s…, the file has %s…: the log was changed after that head was taken",
				h.time.UTC().Format(time.RFC3339), grouped(seq), h.hash[:8], hash[:8])
			return
		}
		l.Heads.Agree += h.lines
		agreed = true
	}
	if old, ok := l.older.at(seq); ok {
		if old != hash {
			l.fail(seq, "event %s is %s… in the older copy and %s… in the file: the log was changed after that copy was taken",
				grouped(seq), old[:8], hash[:8])
			return
		}
		l.Against.Agree++
		agreed = true
	}
	if agreed {
		l.ComparedTo, l.open, l.Unproven = seq, 0, l.lost
	}
}

// finish looks at what is left once the files are read: heads and older events past the end.
func (v *auditVerifier) finish() {
	for _, l := range v.order {
		if l.Break == nil {
			l.end()
		}
		l.Holds = l.Break == nil && v.cut == ""
	}
}

func (l *auditLog) end() {
	for _, h := range l.heads {
		// events are in the order of their times: a log that goes on after the head was taken holds the head's event
		if h.time.Add(headClockSkew).Before(l.lastTime) {
			l.fail(h.seq, "event %s is missing: a head recorded on %s names it, and the file, which goes on after that time, "+
				"ends at %s", grouped(h.seq), h.time.UTC().Format(time.RFC3339), grouped(l.Last))
			return
		}
		l.Heads.After += h.lines
	}
	if l.older == nil {
		return
	}
	l.Against.Before = min(max(l.First-1-l.older.first, 0), int64(len(l.older.hashes)))
	if last := l.older.first + int64(len(l.older.hashes)) - 1; last > l.Last {
		l.Against.After = last - max(l.Last, l.older.first-1)
		l.fail(l.Last+1, "the file ends at event %s and the older copy at %s: the end of the log was removed after that copy "+
			"was taken, or this file is the older one or holds a part of the log", grouped(l.Last), grouped(last))
	}
}

func (v *auditVerifier) print(w io.Writer) {
	alone := false
	for _, l := range v.order {
		state := "holds"
		if l.Break != nil {
			state = "DOES NOT HOLD"
		}
		fmt.Fprintf(w, "%s  events %s to %s  %s\n", l.Log, grouped(l.First), grouped(max(l.Last, l.First)), state)
		if l.Break != nil {
			fmt.Fprintf(w, "  %s\n", l.Break.Reason)
			continue
		}
		if l.First > 1 {
			fmt.Fprintf(w, "  starts at %s: earlier events were purged by retention, or are not in the file\n", grouped(l.First))
		}
		if l.Redacted > 0 {
			fmt.Fprintf(w, "  %s shown with a pseudonym, checked by their links only: their contents cannot be checked here\n",
				grouped(l.Redacted))
		}
		if l.Repeated > 0 {
			fmt.Fprintf(w, "  %s delivered more than once, the same each time\n", grouped(l.Repeated))
		}
		for _, c := range []struct {
			what string
			*auditCompared
		}{{"heads", l.Heads}, {"older copy", l.Against}} {
			if c.auditCompared == nil {
				continue
			}
			fmt.Fprintf(w, "  %s: %s agree", c.what, grouped(c.Agree))
			if c.Before > 0 {
				fmt.Fprintf(w, ", %s not covered (before this file)", grouped(c.Before))
			}
			if c.After > 0 {
				fmt.Fprintf(w, ", %s after this file", grouped(c.After))
			}
			fmt.Fprintln(w)
		}
		if l.ComparedTo >= l.First && l.ComparedTo < l.Last {
			fmt.Fprintf(w, "  compared up to event %s: nothing kept outside speaks for the events after it\n", grouped(l.ComparedTo))
		}
		if l.Unproven > 0 {
			fmt.Fprintf(w, "  %s events before that are not proven: an event with a pseudonym stands between them and the next head\n",
				grouped(l.Unproven))
		}
		alone = alone || l.ComparedTo < l.First
	}
	if v.cut != "" {
		fmt.Fprintf(w, "%s: the file ends in the middle of an event\n", printable(v.cut))
	}
	others := func(what string, n int) {
		if n > 0 {
			fmt.Fprintf(w, "%s logs in the %s are not in these files\n", grouped(int64(n)), what)
		}
	}
	others("file of heads", missingLogs(v.heads, v.logs))
	others("older copy", missingLogs(v.older, v.logs))
	if !v.broken() && alone && !v.record {
		what := "This shows"
		if v.heads != nil || v.older != nil {
			what = "For a log that nothing was compared with, this shows"
		}
		fmt.Fprintln(w, what+" the file is whole and unchanged since it was written. It cannot show that the database was not "+
			"rewritten before: for that, give heads or an older copy kept somewhere else (--heads, --against).")
	}
}

func missingLogs[T any](in map[string]T, logs map[string]*auditLog) (n int) {
	for name := range in {
		if logs[name] == nil {
			n++
		}
	}
	return n
}

// readHeads reads what matura audit head printed, each log's heads in the order of their positions.
func readHeads(r io.Reader) (map[string][]auditHeadLine, error) {
	type key struct {
		log  string
		seq  int64
		hash string
	}
	all := map[key]auditHeadLine{}
	line := func(raw []byte) error {
		f := strings.Fields(string(raw))
		bad := errors.New("is not a head as matura audit head prints it")
		if len(f) != 4 {
			return bad
		}
		at, err := time.Parse(time.RFC3339, f[0])
		seq, err2 := strconv.ParseInt(f[2], 10, 64)
		if err != nil || err2 != nil || seq < 0 || !isHash(f[3]) {
			return bad
		}
		if f[1] != installationLog {
			id, err := uuid.Parse(f[1])
			if err != nil {
				return bad
			}
			f[1] = id.String()
		}
		k := key{f[1], seq, f[3]}
		h, known := all[k]
		if !known || at.Before(h.time) {
			h.time = at
		}
		h.seq, h.hash, h.lines = seq, f[3], h.lines+1
		all[k] = h
		return nil
	}
	cut, err := eachLine(r, line)
	if err != nil {
		return nil, err
	}
	if cut {
		return nil, errors.New("the last line has no end: it may be cut")
	}
	if len(all) == 0 {
		return nil, errors.New("holds no heads")
	}
	out := map[string][]auditHeadLine{}
	for k, h := range all {
		out[k.log] = append(out[k.log], h)
	}
	for _, hs := range out {
		slices.SortFunc(hs, func(a, b auditHeadLine) int {
			return cmp.Or(cmp.Compare(a.seq, b.seq), a.time.Compare(b.time))
		})
	}
	return out, nil
}

// grouped writes a number with commas between thousands.
func grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// --- head -----------------------------------------------------------------------------------------------------------

func auditHeadCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura audit head", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := urlFlag(fs)
	tenant := fs.String("tenant", "", "one organisation's log: its id or its slug")
	installation := fs.Bool("installation", false, "the installation's own log")
	all := fs.Bool("all", false, "the installation's log and every organisation's")
	fs.Usage = func() {
		fmt.Fprint(stderr, auditHeadUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	fail := func(status int, err error) int {
		fmt.Fprintf(stderr, "matura audit head: %v\n", err)
		return status
	}
	if fs.NArg() > 0 {
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	asked := 0
	for _, one := range []bool{*tenant != "", *installation, *all} {
		if one {
			asked++
		}
	}
	if asked != 1 {
		return fail(2, errors.New("give one of --tenant, --installation and --all"))
	}
	api, err := newAPIClient(*base)
	if err != nil {
		return fail(1, err)
	}
	h := headReader{api: api, stdout: stdout, stderr: stderr}
	if err := h.run(*tenant, *all); err != nil {
		return fail(1, err)
	}
	if h.broken {
		return exitAuditBroken
	}
	return 0
}

type headReader struct {
	api            *apiClient
	stdout, stderr io.Writer
	operator       bool
	broken         bool
}

func (h *headReader) get(path string, into any) error {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	_, raw, err := h.api.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("reading the answer: %w", err)
	}
	return nil
}

func (h *headReader) run(tenant string, all bool) error {
	// who asks decides where to ask: a request to the wrong place would be refused, and recorded in the log
	h.operator = strings.HasPrefix(h.api.creds.token, store.OperatorTokenPrefix)
	if !h.operator {
		var me struct{ Operator bool }
		if err := h.get("/v1/me", &me); err != nil {
			return err
		}
		h.operator = me.Operator
	}
	if tenant == "" && !h.operator {
		return errors.New("only an operator can read the installation's log or every organisation's; an owner or admin " +
			"gives --tenant")
	}
	if tenant != "" {
		id, err := uuid.Parse(tenant)
		if err != nil {
			if id, err = h.bySlug(tenant); err != nil {
				return err
			}
		}
		found, err := h.print(id.String())
		if err == nil && !found {
			err = fmt.Errorf("maturad knows no audit log of %s", id)
		}
		return err
	}
	if _, err := h.print(installationLog); err != nil || !all {
		return err
	}
	return h.tenants("", func(id uuid.UUID, _ string) (bool, error) {
		_, err := h.print(id.String())
		return err == nil, err
	})
}

// tenants calls fn with each organisation the caller sees, for as long as it answers true.
func (h *headReader) tenants(search string, fn func(id uuid.UUID, slug string) (bool, error)) error {
	path, q := "/v1/tenants", url.Values{"limit": {"200"}}
	if h.operator {
		path = "/admin/v1/tenants"
		if search != "" {
			q.Set("q", search)
		}
	}
	for {
		var page struct {
			Items []struct {
				ID   uuid.UUID `json:"id"`
				Slug string    `json:"slug"`
			} `json:"items"`
			Next string `json:"next_cursor"`
		}
		if err := h.get(path+"?"+q.Encode(), &page); err != nil {
			return err
		}
		for _, t := range page.Items {
			if more, err := fn(t.ID, t.Slug); err != nil || !more {
				return err
			}
		}
		if page.Next == "" {
			return nil
		}
		q.Set("cursor", page.Next)
	}
}

func (h *headReader) bySlug(slug string) (id uuid.UUID, err error) {
	err = h.tenants(slug, func(one uuid.UUID, its string) (bool, error) {
		if its == slug {
			id = one
		}
		return its != slug, nil
	})
	if err == nil && id == uuid.Nil {
		err = fmt.Errorf("no organisation %q", printable(slug))
	}
	return id, err
}

// print writes the head of one log, and says whether the log has any event.
func (h *headReader) print(log string) (bool, error) {
	path := "/admin/v1/audit:verify?tenant=" + log
	if !h.operator {
		path = "/v1/tenants/" + log + "/audit:verify"
	}
	var v store.AuditVerification
	if err := h.get(path, &v); err != nil {
		return false, fmt.Errorf("%s: %w", log, err)
	}
	if v.HeadSeq == 0 {
		return false, nil
	}
	if !isHash(v.HeadHash) {
		return false, fmt.Errorf("%s: the answer holds no head", log)
	}
	if _, err := fmt.Fprintf(h.stdout, "%s %s %d %s\n", time.Now().UTC().Format(time.RFC3339), log, v.HeadSeq, v.HeadHash); err != nil {
		return true, err
	}
	if v.FirstBreak != nil {
		h.broken = true
		fmt.Fprintf(h.stderr, "matura audit head: %s: maturad's own check finds the log broken at event %s: %s\n", log,
			grouped(v.FirstBreak.Seq), printable(v.FirstBreak.Reason))
	}
	return true, nil
}
