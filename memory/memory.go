// Package memory implements lipstick's memory layer: a file contract, not a
// memory database.
//
// The contract follows the architecture (documents/archirecture §10 and
// documents/research/2026-12-12-agent-memory.md):
//
//   - MEMORY.md is the curated layer, written deliberately.
//   - memory/YYYY-MM-DD.md is the append-only daily log.
//
// Materialize copies these files into a session workspace, where any harness
// reads and writes them with its native file tools. Capture copies the result
// back into the durable store at session settle. No protocol injection is
// involved, which is the whole point of "files are memory".
//
// A sidecar ledger (memory/.ledger/events.jsonl) records stable IDs,
// provenance, revisions, digests, validity and status. The markdown files are
// projections of that ledger, not a second source of truth. Curate and Dream
// create new revisions instead of destroying history; Capture records edits as
// new records with supersedes/derived_from lineage. Forget, Withhold and
// Incognito are first-class controls, and SearchOptions.At resolves memory at a
// point in time rather than only "now".
//
// Security is part of the contract, not an add-on:
//
//   - every write goes through an Authorizer (the PolicyEngine seam);
//   - external content (mail, web) is written to a quarantine directory and is
//     excluded from injection and search unless explicitly requested;
//   - files are 0600, directories 0700, and writes are atomic renames;
//   - Forget redacts content, Purge hard-deletes, Erase cascades through the
//     whole scope, and Capture cannot resurrect forgotten or withheld records.
//
// The package deliberately ships no embeddings or vector index. The research
// is unambiguous that simple retrieval plus curated files is competitive, so
// Search is a deterministic line scan; a vector backend can implement the same
// shape later without changing callers.
//
// Host lifecycle:
//
//	session start:  Injection (prompt) or Materialize (file-native harness)
//	turn end:       AppendDaily
//	pre-compaction: Flush
//	session settle: Capture
//	background:     Dream (a Host Run, off the critical path)
package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/memory/vector"
)

const (
	// CuratedFile is the curated, long-lived memory document.
	CuratedFile = "MEMORY.md"
	// DailyDir holds append-only daily logs and the quarantine subdirectory.
	DailyDir = "memory"
	// QuarantineDir holds external content that has not been promoted by a
	// human or a policy decision. It is never injected by default.
	QuarantineDir = "memory/.quarantine"
	// DateLayout is the daily file name layout.
	DateLayout = "2006-01-02"

	// FileMode and DirMode are enforced on every materialized and durable
	// file. The CVE-2026-34450 / CVE-2026-41686 lessons are why these are
	// constants here and asserted in tests.
	FileMode os.FileMode = 0o600
	DirMode  os.FileMode = 0o700

	// MaxFileBytes bounds one memory document. A memory file is prompt
	// material, not a data lake; refusing giant files also prevents a
	// runaway agent from turning capture into a disk-filling operation.
	MaxFileBytes = 1 << 20 // 1 MiB

	// DefaultContextBudget is how much memory text is injected at session
	// start when the caller does not set a budget.
	DefaultContextBudget = 32 * 1024 // 32 KiB
	// DefaultContextDays is how many days of daily logs are injected
	// (today and yesterday, per the OpenClaw/Anthropic pattern).
	DefaultContextDays = 2
	// DefaultDreamDays is how far back dreaming reads daily logs.
	DefaultDreamDays = 7
)

// Stable provenance sources.
const (
	SourceAgent    = "agent"
	SourceUser     = "user"
	SourceDreaming = "dreaming"
	SourceExternal = "external"
)

// Trust separates content the agent may treat as instructions from content
// that is merely data. External material is untrusted until promoted.
type Trust string

const (
	Trusted   Trust = "trusted"
	Untrusted Trust = "untrusted"
)

// Provenance records where a memory entry came from. Ref is opaque to the
// memory layer (a URL, message id, channel handle) and is useful for audit and
// for tracing a poisoned entry back to its source.
type Provenance struct {
	Source string `json:"source"`
	Ref    string `json:"ref,omitempty"`
	Trust  Trust  `json:"trust"`
}

// normalize fills the zero value with the safe local default. External content
// defaults to untrusted even when the caller forgot to say so.
func (p Provenance) normalize() Provenance {
	p.Source = sanitizeInline(p.Source)
	if p.Source == "" {
		p.Source = SourceAgent
	}
	p.Ref = sanitizeInline(p.Ref)
	switch p.Trust {
	case Trusted, Untrusted:
		// Explicit.
	default:
		if p.Source == SourceExternal {
			p.Trust = Untrusted
		} else {
			p.Trust = Trusted
		}
	}
	return p
}

// Entry is one daily-log record.
type Entry struct {
	At         time.Time
	Text       string
	Provenance Provenance
	// Entities are optional host-supplied entity names for graph resolution.
	// The memory layer does not extract them with a model.
	Entities []string
}

// Errors reported by the memory layer.
var (
	ErrNotFound    = errors.New("memory: not found")
	ErrEmptyEntry  = errors.New("memory: entry is empty")
	ErrInvalidPath = errors.New("memory: invalid path")
	ErrTooLarge    = errors.New("memory: file too large")
	ErrDenied      = errors.New("memory: write denied")
)

// WriteOp is the kind of mutation a policy decision is being asked about.
type WriteOp string

const (
	OpCurate           WriteOp = "curate"
	OpAppendDaily      WriteOp = "append_daily"
	OpAppendQuarantine WriteOp = "append_quarantine"
	OpSync             WriteOp = "sync" // capture from a workspace
	OpDream            WriteOp = "dream"
	OpErase            WriteOp = "erase"
	OpForget           WriteOp = "forget"
	OpWithhold         WriteOp = "withhold"
	OpRelease          WriteOp = "release"
	OpPurge            WriteOp = "purge"
	OpRollback         WriteOp = "rollback"
)

// WriteRequest is what an Authorizer sees before a memory mutation. Content is
// the exact bytes to be persisted, so a policy can inspect what the agent
// wants to remember instead of judging an opaque intent.
type WriteRequest struct {
	Op         WriteOp
	Path       string   // logical path, slash-separated, relative to the store
	IDs        []string // records selected by a control operation, when known
	Content    []byte
	Provenance Provenance
}

// Authorizer is the PolicyEngine seam. A nil Authorizer allows writes, which is
// only appropriate for local, single-user embedding; daemon and shared
// deployments must install one.
type Authorizer interface {
	AuthorizeWrite(ctx context.Context, req WriteRequest) error
}

// AuthorizerFunc adapts a function to Authorizer.
type AuthorizerFunc func(ctx context.Context, req WriteRequest) error

// AuthorizeWrite implements Authorizer.
func (f AuthorizerFunc) AuthorizeWrite(ctx context.Context, req WriteRequest) error {
	return f(ctx, req)
}

// Option configures a Store.
type Option func(*Store)

// WithAuthorizer installs the write policy. Passing nil is equivalent to not
// setting one.
func WithAuthorizer(a Authorizer) Option {
	return func(s *Store) { s.auth = a }
}

// WithSemanticIndex enables optional vector retrieval. The memory layer never
// owns a model endpoint: the host supplies the Embedder and an Index
// implementation. Writes embed and upsert; Forget/Purge delete; Erase clears.
// If either dependency is nil, semantic search reports that it is unavailable.
func WithSemanticIndex(embedder vector.Embedder, index vector.Index) Option {
	return func(s *Store) {
		s.embedder = embedder
		s.vecIndex = index
	}
}

// Store is one memory scope. The Host decides the scope (an agent instance,
// optionally narrowed to a principal) and gives each scope its own directory.
// Sessions never share a Store by accident; they share one deliberately.
type Store struct {
	root string
	auth Authorizer

	// mu serializes durable mutations so concurrent daily appends cannot
	// lose each other via read-modify-write.
	mu sync.Mutex

	incogMu   sync.RWMutex
	incognito map[string]bool

	embedder vector.Embedder
	vecIndex vector.Index
}

// Open prepares a durable memory directory and returns its Store. The
// directory is created with 0700 if missing.
func Open(root string, opts ...Option) (*Store, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("memory: root is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("memory: resolve root: %w", err)
	}
	if mkErr := os.MkdirAll(abs, DirMode); mkErr != nil {
		return nil, fmt.Errorf("memory: create root: %w", mkErr)
	}
	// Store the canonical path so every later containment check is against
	// the real directory, not a symlinked alias.
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("memory: resolve root: %w", err)
	}
	if chmodErr := os.Chmod(resolved, DirMode); chmodErr != nil {
		return nil, fmt.Errorf("memory: secure root: %w", chmodErr)
	}
	s := &Store{root: resolved, incognito: make(map[string]bool)}
	for _, opt := range opts {
		opt(s)
	}
	// v0 stores (markdown only) are imported once so the first ledger write
	// cannot overwrite entries that predate the ledger.
	imported, err := s.importLegacy()
	if err != nil {
		return nil, err
	}
	if imported && s.SemanticSearchEnabled() {
		if err := s.ReindexSemantic(context.Background()); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Root is the canonical durable directory.
func (s *Store) Root() string { return s.root }

// AppendDaily appends one entry to the daily log for Entry.At. External
// (untrusted) entries go to the quarantine log instead, where injection and
// search do not see them by default.
func (s *Store) AppendDaily(ctx context.Context, e Entry) (string, error) {
	if err := s.checkIncognito(ctx); err != nil {
		return "", err
	}
	text := strings.TrimRight(e.Text, "\n")
	if strings.TrimSpace(text) == "" {
		return "", ErrEmptyEntry
	}
	at := e.At
	if at.IsZero() {
		at = time.Now()
	}
	prov := e.Provenance.normalize()

	rel := dailyPath(at)
	op := OpAppendDaily
	if prov.Trust == Untrusted {
		rel = quarantinePath(at)
		op = OpAppendQuarantine
	}
	record := Record{
		ID:        newRecordID(),
		Kind:      KindDaily,
		Path:      rel,
		Text:      text,
		CreatedAt: at,
		ValidFrom: at,
		Status:    StatusActive,
		Source:    prov,
		Revision:  1,
		Digest:    digestOf(text),
		SessionID: SessionID(ctx),
		Entities:  cleanEntities(e.Entities),
	}
	block := []byte(formatRecordEntry(record))

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.authorize(ctx, WriteRequest{Op: op, Path: rel, Content: block, Provenance: prov}); err != nil {
		return "", err
	}
	l, err := s.loadLedger()
	if err != nil {
		return "", err
	}
	l.events = append(l.events, ledgerEvent{Op: opPut, At: at, Record: &record})
	l.fold()
	data, err := buildDailyView(l, rel)
	if err != nil {
		return "", err
	}
	if err := s.saveLedger(l); err != nil {
		return "", err
	}
	if err := atomicWrite(s.root, rel, data); err != nil {
		return "", fmt.Errorf("memory: append %s: %w", rel, err)
	}
	if err := s.indexRecords(ctx, []Record{record}); err != nil {
		return "", err
	}
	return rel, nil
}

// Curate replaces MEMORY.md. It is the only way to rewrite the curated layer;
// the agent-facing tool has the same path through the Authorizer. Each call
// creates a new revision linked to its predecessor; history is never destroyed.
func (s *Store) Curate(ctx context.Context, content []byte, p Provenance) error {
	if err := s.checkIncognito(ctx); err != nil {
		return err
	}
	prov := p.normalize()
	data := normalizeDocument(content)
	if len(data) > MaxFileBytes {
		return fmt.Errorf("%w: %s", ErrTooLarge, CuratedFile)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, _, statErr := lstatSafe(s.root, CuratedFile); statErr != nil && !errors.Is(statErr, ErrNotFound) {
		return statErr
	}
	l, err := s.loadLedger()
	if err != nil {
		return err
	}
	current, hasCurrent := latestCurated(l, time.Time{}, false)
	if hasCurrent && bytes.Equal([]byte(current.Text), data) {
		return nil
	}
	now := time.Now()
	rec := Record{
		ID:        newRecordID(),
		Kind:      KindCurated,
		Path:      CuratedFile,
		Text:      string(data),
		CreatedAt: now,
		ValidFrom: now,
		Status:    StatusActive,
		Source:    prov,
		Revision:  nextCuratedRevision(l),
		Digest:    digestOf(string(data)),
		SessionID: SessionID(ctx),
	}
	if hasCurrent {
		rec.Supersedes = []string{current.ID}
		rec.DerivedFrom = []string{current.ID}
		l.events = append(l.events, ledgerEvent{Op: opStatus, At: now, ID: current.ID, Status: StatusSuperseded, ValidUntil: &now})
	}
	if err := s.authorize(ctx, WriteRequest{Op: OpCurate, Path: CuratedFile, Content: data, Provenance: prov}); err != nil {
		return err
	}
	if err := s.appendRecord(l, rec); err != nil {
		return err
	}
	if err := s.rebuildCuratedView(l); err != nil {
		return err
	}
	return s.indexRecords(ctx, []Record{rec})
}

// Flush records a host-generated summary of a turn or a compaction. It exists
// as a named lifecycle step so hosts do not invent their own provenance for
// "memory written because context is about to disappear".
func (s *Store) Flush(ctx context.Context, at time.Time, summary string) (string, error) {
	return s.AppendDaily(ctx, Entry{
		At:         at,
		Text:       summary,
		Provenance: Provenance{Source: SourceAgent, Ref: "compaction_flush", Trust: Trusted},
	})
}

// ReadCurated returns the curated layer. A missing MEMORY.md is ErrNotFound.
func (s *Store) ReadCurated(ctx context.Context) ([]byte, error) { return s.ReadFile(ctx, CuratedFile) }

// ReadFile returns one logical memory file. The path must be the curated file,
// a dated daily log, or a dated quarantine log; traversal and arbitrary files
// are rejected.
func (s *Store) ReadFile(_ context.Context, rel string) ([]byte, error) {
	clean, err := cleanMemoryPath(rel)
	if err != nil {
		return nil, err
	}
	return s.read(clean)
}

// List returns the memory documents that exist, ordered by logical path.
// Quarantine is included because this is an administrative view; injection and
// search apply their own filters.
func (s *Store) List(_ context.Context) ([]string, error) {
	docs, err := s.documents(true)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = d.path
	}
	return out, nil
}

// Erase removes the entire memory scope: curated, daily and quarantine files.
// It is the cascade endpoint for a user deletion request. The Store directory
// itself remains so the scope can be reused.
func (s *Store) Erase(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.authorize(ctx, WriteRequest{Op: OpErase, Path: "*"}); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.root, DailyDir)); err != nil {
		return fmt.Errorf("memory: erase daily: %w", err)
	}
	if err := os.Remove(filepath.Join(s.root, CuratedFile)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("memory: erase curated: %w", err)
	}
	if s.vecIndex != nil {
		if err := s.vecIndex.Clear(ctx); err != nil {
			return fmt.Errorf("memory: clear semantic index: %w", err)
		}
	}
	return nil
}

func (s *Store) authorize(ctx context.Context, req WriteRequest) error {
	if s.auth == nil {
		return nil
	}
	if err := s.auth.AuthorizeWrite(ctx, req); err != nil {
		return errors.Join(ErrDenied, err)
	}
	return nil
}

func (s *Store) read(rel string) ([]byte, error) {
	return readFileIn(s.root, rel)
}

func (s *Store) documents(includeQuarantine bool) ([]document, error) {
	var out []document
	if data, err := s.read(CuratedFile); err == nil {
		out = append(out, document{path: CuratedFile, content: data})
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	daily, err := listDated(s.root, DailyDir)
	if err != nil {
		return nil, err
	}
	out = append(out, daily...)
	if includeQuarantine {
		q, err := listDated(s.root, QuarantineDir)
		if err != nil {
			return nil, err
		}
		out = append(out, q...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

type document struct {
	path    string
	content []byte
}

func listDated(root, dir string) ([]document, error) {
	dirPath := filepath.Join(root, filepath.FromSlash(dir))
	info, err := os.Lstat(dirPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("memory: stat %s: %w", dir, err)
	case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
		return nil, fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, dir)
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, fmt.Errorf("memory: list %s: %w", dir, err)
	}
	var out []document
	for _, ent := range entries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		if _, ok := parseDatedFile(ent.Name()); !ok {
			continue
		}
		rel := path.Join(dir, ent.Name())
		data, err := readFileIn(root, rel)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		out = append(out, document{path: rel, content: data})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// datePath returns "memory/YYYY-MM-DD.md" or the quarantine equivalent.
func dailyPath(at time.Time) string {
	return path.Join(DailyDir, at.Format(DateLayout)+".md")
}

func quarantinePath(at time.Time) string {
	return path.Join(QuarantineDir, at.Format(DateLayout)+".md")
}

func parseDatedFile(name string) (time.Time, bool) {
	if !strings.HasSuffix(name, ".md") {
		return time.Time{}, false
	}
	t, err := time.Parse(DateLayout, strings.TrimSuffix(name, ".md"))
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func normalizeDocument(content []byte) []byte {
	if len(content) == 0 {
		return content
	}
	if content[len(content)-1] == '\n' {
		return content
	}
	out := make([]byte, len(content)+1)
	copy(out, content)
	out[len(content)] = '\n'
	return out
}

func sanitizeInline(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		default:
			return r
		}
	}, s)
	return truncateAtBoundary(s, 200)
}
