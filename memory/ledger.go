package memory

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const ledgerPath = "memory/.ledger/events.jsonl"

// RecordKind classifies a memory record's role.
type RecordKind string

const (
	KindDaily   RecordKind = "daily"
	KindCurated RecordKind = "curated"
	KindSummary RecordKind = "summary"
	KindFact    RecordKind = "fact"
)

// RecordStatus is the lifecycle state of a record. It is separate from the
// text: a withheld record keeps its content but is not injected, while a
// forgotten record is redacted.
type RecordStatus string

const (
	StatusActive     RecordStatus = "active"
	StatusSuperseded RecordStatus = "superseded"
	StatusWithheld   RecordStatus = "withheld"
	StatusForgotten  RecordStatus = "forgotten"
)

// Record is one entry in the memory ledger. Daily records carry one entry's
// text; curated records carry a full MEMORY.md revision. Supersedes and
// DerivedFrom preserve lineage so a poisoned or replaced fact can be traced and
// repaired instead of silently overwritten.
type Record struct {
	ID          string       `json:"id"`
	Kind        RecordKind   `json:"kind"`
	Path        string       `json:"path"`
	Text        string       `json:"text,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	ValidFrom   time.Time    `json:"valid_from"`
	ValidUntil  *time.Time   `json:"valid_until,omitempty"`
	Supersedes  []string     `json:"supersedes,omitempty"`
	DerivedFrom []string     `json:"derived_from,omitempty"`
	Status      RecordStatus `json:"status"`
	Source      Provenance   `json:"source"`
	Revision    int          `json:"revision"`
	Digest      string       `json:"digest"`
	SessionID   string       `json:"session_id,omitempty"`
	Entities    []string     `json:"entities,omitempty"`
}

type ledgerOp string

const (
	opPut    ledgerOp = "put"
	opStatus ledgerOp = "status"
	opRedact ledgerOp = "redact"
	opDelete ledgerOp = "delete"
)

type ledgerEvent struct {
	Op         ledgerOp     `json:"op"`
	At         time.Time    `json:"at"`
	Record     *Record      `json:"record,omitempty"`
	ID         string       `json:"id,omitempty"`
	Status     RecordStatus `json:"status,omitempty"`
	ValidUntil *time.Time   `json:"valid_until,omitempty"`
}

type ledger struct {
	events  []ledgerEvent
	records map[string]Record
}

func emptyLedger() *ledger { return &ledger{records: make(map[string]Record)} }

func (l *ledger) fold() {
	l.records = make(map[string]Record)
	for _, ev := range l.events {
		switch ev.Op {
		case opPut:
			if ev.Record != nil && ev.Record.ID != "" {
				l.records[ev.Record.ID] = *ev.Record
			}
		case opStatus:
			r, ok := l.records[ev.ID]
			if !ok {
				continue
			}
			r.Status = ev.Status
			if ev.ValidUntil != nil {
				r.ValidUntil = ev.ValidUntil
			}
			l.records[ev.ID] = r
		case opRedact:
			r, ok := l.records[ev.ID]
			if !ok {
				continue
			}
			r.Status = ev.Status
			r.Text = ""
			if ev.ValidUntil != nil {
				r.ValidUntil = ev.ValidUntil
			}
			l.records[ev.ID] = r
		case opDelete:
			delete(l.records, ev.ID)
		}
	}
}

func (s *Store) loadLedger() (*ledger, error) {
	l := emptyLedger()
	info, p, err := lstatSafe(s.root, ledgerPath)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return l, nil
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: ledger is not a regular file", ErrInvalidPath)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("memory: open ledger: %w", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*MaxFileBytes)
	for sc.Scan() {
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var ev ledgerEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("memory: corrupt ledger: %w", err)
		}
		l.events = append(l.events, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("memory: read ledger: %w", err)
	}
	l.fold()
	return l, nil
}

func (s *Store) saveLedger(l *ledger) error {
	if len(l.events) == 0 {
		if err := os.Remove(filepath.Join(s.root, filepath.FromSlash(ledgerPath))); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("memory: remove ledger: %w", err)
		}
		return nil
	}
	var b strings.Builder
	for _, ev := range l.events {
		line, err := json.Marshal(ev)
		if err != nil {
			return fmt.Errorf("memory: encode ledger: %w", err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := atomicWrite(s.root, ledgerPath, []byte(b.String())); err != nil {
		return fmt.Errorf("memory: write ledger: %w", err)
	}
	return nil
}

// appendRecord persists a new record and rebuilds the affected markdown view.
// Callers hold Store.mu.
func (s *Store) appendRecord(l *ledger, r Record) error {
	l.events = append(l.events, ledgerEvent{Op: opPut, At: r.CreatedAt, Record: &r})
	if err := s.saveLedger(l); err != nil {
		return err
	}
	l.fold()
	return nil
}

// setRecordStatus appends status events. Callers hold Store.mu.
func (s *Store) setRecordStatus(l *ledger, ids []string, status RecordStatus, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	for _, id := range ids {
		l.events = append(l.events, ledgerEvent{Op: opStatus, At: at, ID: id, Status: status})
	}
	if err := s.saveLedger(l); err != nil {
		return err
	}
	l.fold()
	return nil
}

func newRecordID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("mem_%d", time.Now().UnixNano())
	}
	return "mem_" + hex.EncodeToString(b[:])
}

func digestOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func nextCuratedRevision(l *ledger) int {
	max := 0
	for _, r := range l.records {
		if r.Kind == KindCurated && r.Revision > max {
			max = r.Revision
		}
	}
	return max + 1
}

// latestCurated returns the newest visible curated record. At zero means
// "currently active"; otherwise it resolves the state at that instant.
func latestCurated(l *ledger, at time.Time, includeSuperseded bool) (Record, bool) {
	var best Record
	found := false
	for _, r := range l.records {
		if r.Kind != KindCurated || !recordVisible(r, at, includeSuperseded) {
			continue
		}
		if !found || r.CreatedAt.After(best.CreatedAt) ||
			(r.CreatedAt.Equal(best.CreatedAt) && r.ID > best.ID) {
			best = r
			found = true
		}
	}
	return best, found
}

// newestCurated returns the newest curated record regardless of status. Capture
// uses it to make sure a stale workspace copy cannot resurrect content the user
// forgot or withheld.
func newestCurated(l *ledger) (Record, bool) {
	var best Record
	found := false
	for _, r := range l.records {
		if r.Kind != KindCurated {
			continue
		}
		if !found || r.CreatedAt.After(best.CreatedAt) ||
			(r.CreatedAt.Equal(best.CreatedAt) && r.ID > best.ID) {
			best = r
			found = true
		}
	}
	return best, found
}

func recordsForPath(l *ledger, rel string, at time.Time, includeSuperseded bool) []Record {
	var out []Record
	for _, r := range l.records {
		if r.Kind != KindDaily || r.Path != rel || !recordVisible(r, at, includeSuperseded) {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func recordVisible(r Record, at time.Time, includeSuperseded bool) bool {
	switch r.Status {
	case StatusForgotten, StatusWithheld:
		return false
	}
	if !at.IsZero() {
		if !r.ValidFrom.IsZero() && r.ValidFrom.After(at) {
			return false
		}
		if r.ValidUntil != nil && !r.ValidUntil.After(at) {
			return false
		}
		return true
	}
	if r.Status == StatusActive || r.Status == "" {
		return true
	}
	return includeSuperseded && r.Status == StatusSuperseded
}

func dailyPathTime(rel string) time.Time {
	t, ok := parseDatedFile(path.Base(rel))
	if !ok {
		return time.Time{}
	}
	return t
}

// formatRecordEntry renders one daily record as a view block. The ID comment
// is how Capture maps an edited block back to its ledger record.
func formatRecordEntry(r Record) string {
	meta := r.CreatedAt.Format("15:04:05") + " · " + r.Source.Source
	if r.Source.Ref != "" {
		meta += " · " + r.Source.Ref
	}
	if r.Source.Trust == Untrusted {
		meta += " · UNTRUSTED"
	}
	return "<!-- mem-id: " + r.ID + " -->\n### " + meta + "\n" + strings.TrimRight(r.Text, "\n") + "\n\n"
}

// formatRecordBody renders a daily record without the ledger comment, for
// prompt injection of historical views.
func formatRecordBody(r Record) string {
	meta := r.CreatedAt.Format("15:04:05") + " · " + r.Source.Source
	if r.Source.Ref != "" {
		meta += " · " + r.Source.Ref
	}
	if r.Source.Trust == Untrusted {
		meta += " · UNTRUSTED"
	}
	return "### " + meta + "\n" + strings.TrimRight(r.Text, "\n") + "\n\n"
}

type parsedEntry struct {
	ID   string
	Text string
}

func parseDailyEntries(content []byte) []parsedEntry {
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	var out []parsedEntry
	var cur *parsedEntry
	var body []string
	inBody := false
	flush := func() {
		if cur == nil {
			return
		}
		cur.Text = strings.TrimRight(strings.Join(body, "\n"), "\n")
		if strings.TrimSpace(cur.Text) != "" {
			out = append(out, *cur)
		}
	}
	for _, line := range lines {
		if id, ok := parseIDComment(line); ok {
			flush()
			cur = &parsedEntry{ID: id}
			body = nil
			inBody = false
			continue
		}
		if cur == nil {
			continue
		}
		if !inBody {
			if strings.HasPrefix(line, "### ") {
				inBody = true
			}
			continue
		}
		body = append(body, line)
	}
	flush()
	return out
}

func parseIDComment(line string) (string, bool) {
	const prefix = "<!-- mem-id: "
	const suffix = " -->"
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
		return "", false
	}
	id := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, prefix), suffix))
	if id == "" {
		return "", false
	}
	return id, true
}

func buildDailyView(l *ledger, rel string) ([]byte, error) {
	recs := recordsForPath(l, rel, time.Time{}, false)
	if len(recs) == 0 {
		return nil, nil
	}
	var b strings.Builder
	for _, r := range recs {
		b.WriteString(formatRecordEntry(r))
	}
	if b.Len() > MaxFileBytes {
		return nil, fmt.Errorf("%w: %s", ErrTooLarge, rel)
	}
	return []byte(b.String()), nil
}

// validateLedgerViews checks that applying the ledger would not exceed the
// per-file limit. Capture calls it before saving so a rejected oversized write
// cannot leave the ledger ahead of the views.
func validateLedgerViews(l *ledger) error {
	paths := make(map[string]struct{})
	for _, r := range l.records {
		if r.Kind == KindDaily {
			paths[r.Path] = struct{}{}
		}
	}
	for p := range paths {
		if _, err := buildDailyView(l, p); err != nil {
			return err
		}
	}
	if r, ok := latestCurated(l, time.Time{}, false); ok && len(r.Text) > MaxFileBytes {
		return fmt.Errorf("%w: %s", ErrTooLarge, CuratedFile)
	}
	return nil
}

// stripViewMeta removes ledger IDs from a view before it is injected into a
// prompt. IDs are capture plumbing, not memory content.
func stripViewMeta(content []byte) []byte {
	lines := strings.Split(string(content), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if _, ok := parseIDComment(line); ok {
			continue
		}
		out = append(out, line)
	}
	return []byte(strings.Join(out, "\n"))
}

// rebuildView rewrites one daily/quarantine view from active records. Callers
// hold Store.mu.
func (s *Store) rebuildView(l *ledger, rel string) error {
	data, err := buildDailyView(l, rel)
	if err != nil {
		return err
	}
	p := filepath.Join(s.root, filepath.FromSlash(rel))
	if len(data) == 0 {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("memory: remove view %s: %w", rel, err)
		}
		return nil
	}
	if err := atomicWrite(s.root, rel, data); err != nil {
		return fmt.Errorf("memory: write view %s: %w", rel, err)
	}
	return nil
}

func (s *Store) rebuildCuratedView(l *ledger) error {
	r, ok := latestCurated(l, time.Time{}, false)
	if !ok {
		if err := os.Remove(filepath.Join(s.root, CuratedFile)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("memory: remove curated view: %w", err)
		}
		return nil
	}
	if err := atomicWrite(s.root, CuratedFile, []byte(r.Text)); err != nil {
		return fmt.Errorf("memory: write curated view: %w", err)
	}
	return nil
}

// rebuildViews projects the ledger back onto the markdown files the harness
// reads. It is the only place control decisions become visible to a session.
func (s *Store) rebuildViews(l *ledger) error {
	paths := make(map[string]struct{})
	for _, r := range l.records {
		if r.Kind == KindDaily {
			paths[r.Path] = struct{}{}
		}
	}
	for _, dir := range []string{DailyDir, QuarantineDir} {
		docs, err := listDated(s.root, dir)
		if err != nil {
			return err
		}
		for _, d := range docs {
			paths[d.path] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(paths))
	for p := range paths {
		ordered = append(ordered, p)
	}
	sort.Strings(ordered)
	for _, p := range ordered {
		if err := s.rebuildView(l, p); err != nil {
			return err
		}
	}
	return s.rebuildCuratedView(l)
}

// History returns every ledger record, including superseded, withheld and
// forgotten ones. Forgotten records keep their identity and digest but not
// their text.
func (s *Store) History(_ context.Context) ([]Record, error) {
	l, err := s.loadLedger()
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(l.records))
	for _, r := range l.records {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Record returns one ledger record by ID. Forgotten records are returned with
// empty text, which is the audit shape rather than a resurrectable copy.
func (s *Store) Record(_ context.Context, id string) (Record, error) {
	l, err := s.loadLedger()
	if err != nil {
		return Record{}, err
	}
	r, ok := l.records[id]
	if !ok {
		return Record{}, ErrNotFound
	}
	return r, nil
}

// HistoryForPath returns the record lineage for one logical path, oldest first.
func (s *Store) HistoryForPath(_ context.Context, rel string) ([]Record, error) {
	clean, err := cleanMemoryPath(rel)
	if err != nil {
		return nil, err
	}
	l, err := s.loadLedger()
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, r := range l.records {
		if r.Path == clean {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// importLegacy migrates v0 markdown files into the ledger exactly once. It is
// intentionally not policy-gated: the content already exists on disk, and the
// migration's job is to prevent the first ledger write from discarding it.
func (s *Store) importLegacy() (bool, error) {
	if _, _, err := lstatSafe(s.root, ledgerPath); err == nil {
		return false, nil
	} else if !errors.Is(err, ErrNotFound) {
		return false, err
	}
	l := emptyLedger()
	now := time.Now()

	if data, err := s.read(CuratedFile); err == nil && len(data) > 0 {
		created := fileModTime(filepath.Join(s.root, CuratedFile), now)
		l.events = append(l.events, ledgerEvent{Op: opPut, At: created, Record: &Record{
			ID:        newRecordID(),
			Kind:      KindCurated,
			Path:      CuratedFile,
			Text:      string(data),
			CreatedAt: created,
			ValidFrom: created,
			Status:    StatusActive,
			Source:    Provenance{Source: SourceAgent, Ref: "legacy", Trust: Trusted},
			Revision:  1,
			Digest:    digestOf(string(data)),
		}})
	}
	for _, dir := range []string{DailyDir, QuarantineDir} {
		docs, err := listDated(s.root, dir)
		if err != nil {
			return false, err
		}
		for _, d := range docs {
			entries := parseDailyEntries(d.content)
			if len(entries) == 0 {
				raw := strings.TrimSpace(string(d.content))
				if raw == "" {
					continue
				}
				entries = []parsedEntry{{Text: raw}}
			}
			created := fileModTime(filepath.Join(s.root, filepath.FromSlash(d.path)), now)
			valid := dailyPathTime(d.path)
			if valid.IsZero() {
				valid = created
			}
			prov := Provenance{Source: SourceAgent, Ref: "legacy", Trust: Trusted}
			if dir == QuarantineDir {
				prov = Provenance{Source: SourceExternal, Ref: "legacy", Trust: Untrusted}
			}
			for _, ent := range entries {
				text := strings.TrimRight(ent.Text, "\n")
				if strings.TrimSpace(text) == "" {
					continue
				}
				id := ent.ID
				if id == "" {
					id = newRecordID()
				}
				if _, exists := l.records[id]; exists {
					continue
				}
				rec := Record{
					ID:        id,
					Kind:      KindDaily,
					Path:      d.path,
					Text:      text,
					CreatedAt: created,
					ValidFrom: valid,
					Status:    StatusActive,
					Source:    prov,
					Revision:  1,
					Digest:    digestOf(text),
				}
				l.events = append(l.events, ledgerEvent{Op: opPut, At: created, Record: &rec})
				l.fold()
			}
		}
	}
	if len(l.events) == 0 {
		return false, nil
	}
	if err := s.saveLedger(l); err != nil {
		return false, err
	}
	return true, nil
}

func fileModTime(p string, fallback time.Time) time.Time {
	info, err := os.Stat(p)
	if err != nil || info.ModTime().IsZero() {
		return fallback
	}
	return info.ModTime()
}

func cleanEntities(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, e := range in {
		e = sanitizeInline(e)
		if e == "" {
			continue
		}
		if _, ok := seen[e]; ok {
			continue
		}
		seen[e] = struct{}{}
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

func recordsForPathKind(l *ledger, rel string, kind RecordKind, at time.Time, includeSuperseded bool) []Record {
	var out []Record
	for _, r := range l.records {
		if r.Kind != kind || r.Path != rel || !recordVisible(r, at, includeSuperseded) {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func latestForPathKind(l *ledger, rel string, kind RecordKind, at time.Time, includeSuperseded bool) (Record, bool) {
	var best Record
	found := false
	for _, r := range l.records {
		if r.Kind != kind || r.Path != rel || !recordVisible(r, at, includeSuperseded) {
			continue
		}
		if !found || r.CreatedAt.After(best.CreatedAt) ||
			(r.CreatedAt.Equal(best.CreatedAt) && r.ID > best.ID) {
			best = r
			found = true
		}
	}
	return best, found
}
