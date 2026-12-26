// Package verify downloads pinned weights from Hugging Face, recomputes each
// file's SHA256, and writes a weights.lock.manifest.json. The manifest is the
// m1 hash-provenance record; m2 sync reuses Fetch (with resume) to build the
// mirror manifest, and --check (m3) diffs a fresh run against a trusted
// baseline manifest for the CI air-gap gate.
package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SuperMarioYL/hflock/internal/lockfile"
	"github.com/SuperMarioYL/hflock/internal/mirror"
)

// Verifier resolves pinned weights via a mirror.Source, hashes each downloaded
// file, and emits a HashManifest.
type Verifier struct {
	Source  mirror.Source
	WorkDir string // download cache dir; default os.TempDir
}

// New returns a Verifier backed by the given source.
func New(s mirror.Source) *Verifier {
	return &Verifier{Source: s}
}

// Result is one fetched file's provenance: the sha256 of the bytes written,
// the byte count, and the cache path those bytes live at.
type Result struct {
	SHA256 string
	Size   int64
	Path   string
}

// Verify runs the full m1 flow over a lockfile and writes the manifest to
// outPath. It returns the populated manifest on success. Every file is
// downloaded fresh (no resume) — the verify trust model is re-download and
// re-hash on every run.
//
// Files covered by more than one pin are fetched and recorded once, keyed by
// the physical (repo, revision, file) identity — the same identity sync.Run
// dedupes and CheckManifest diffs on — so overlapping pins cannot duplicate
// manifest rows or downloads.
func (v *Verifier) Verify(ctx context.Context, lock *lockfile.WeightLock, outPath string) (*lockfile.HashManifest, error) {
	if lock == nil {
		return nil, fmt.Errorf("verify: nil lockfile")
	}
	if v.Source == nil {
		return nil, fmt.Errorf("verify: no source configured")
	}
	m := &lockfile.HashManifest{
		LockVersion: lock.Version,
		GeneratedAt: time.Now().UTC(),
	}
	seen := make(map[fileKey]bool)
	for _, w := range lock.Weights {
		files, err := v.Source.ListFiles(ctx, w.Repo, w.Revision, w.Files)
		if err != nil {
			return nil, fmt.Errorf("list %s@%s: %w", w.Repo, w.Revision, err)
		}
		for _, f := range files {
			k := fileKey{repo: w.Repo, revision: w.Revision, file: f}
			if seen[k] {
				continue
			}
			seen[k] = true
			res, err := Fetch(ctx, v.Source, v.WorkDir, w.Repo, w.Revision, f, false)
			if err != nil {
				return nil, fmt.Errorf("verify %s@%s/%s: %w", w.Repo, w.Revision, f, err)
			}
			m.Entries = append(m.Entries, lockfile.HashEntry{
				Repo:     w.Repo,
				Revision: w.Revision,
				File:     f,
				SHA256:   res.SHA256,
				Size:     res.Size,
				// Mirrors intentionally empty here; m2 sync populates the
				// manifest it emits with the upload targets.
			})
		}
	}
	if err := lockfile.WriteManifest(outPath, m); err != nil {
		return nil, err
	}
	return m, nil
}

// fileKey is the physical identity of one pinned file: the same (repo,
// revision, file) triple the cache path keys on, sync.Run dedupes on, and
// CheckManifest diffs on.
type fileKey struct {
	repo     string
	revision string
	file     string
}

// Fetch downloads one file into the workdir cache while hashing the stream,
// so the recorded hash always reflects the bytes actually written to disk.
//
// With resume == false the cache file is truncated and the file downloaded
// whole. With resume == true and an immutable full commit-sha revision, a
// partial cache file is completed with a Range request: 206 appends the
// remainder, a 200 (server ignored the range) restarts from zero, and a 416
// whose advertised total equals the cached size means the file is already
// complete on disk and is hashed locally without downloading anything.
//
// A mutable revision (branch, tag, unresolved ref) is never resumed: the same
// URL can serve different bytes after an upstream change, so cached bytes may
// be stale or a hybrid of two renditions. Any existing cache file is
// truncated and the file is fetched fresh with no Range request.
func Fetch(ctx context.Context, src mirror.Source, workDir, repo, revision, file string, resume bool) (Result, error) {
	if src == nil {
		return Result{}, fmt.Errorf("fetch: no source configured")
	}
	cachePath, err := cachePath(workDir, repo, revision, file)
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		return Result{}, fmt.Errorf("create cache dir: %w", err)
	}

	if resume && isImmutableCommitID(revision) {
		if info, statErr := os.Stat(cachePath); statErr == nil && info.Size() > 0 {
			res, done, err := resumeFrom(ctx, src, cachePath, info.Size(), repo, revision, file)
			if err != nil {
				return Result{}, err
			}
			if done {
				return res, nil
			}
			// done == false: the partial append was unusable (server
			// ignored the range or the cache is stale) — fall through to a
			// fresh fetch, which truncates the cache.
		}
	}

	f, err := os.Create(cachePath)
	if err != nil {
		return Result{}, fmt.Errorf("create cache file %s: %w", cachePath, err)
	}
	h := sha256.New()
	start, n, err := src.Download(ctx, repo, revision, file, 0, io.MultiWriter(f, h))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Result{}, err
	}
	if start != 0 {
		return Result{}, fmt.Errorf("fetch %s: server returned offset %d for a full request", file, start)
	}
	return Result{SHA256: hex.EncodeToString(h.Sum(nil)), Size: n, Path: cachePath}, nil
}

// resumeFrom continues a partially cached download. done == false (with a nil
// error) tells the caller the attempt was unusable and a full restart is
// required; the corrupted partial append is left for the caller's truncating
// re-create.
func resumeFrom(ctx context.Context, src mirror.Source, cachePath string, cached int64, repo, revision, file string) (res Result, done bool, err error) {
	f, err := os.OpenFile(cachePath, os.O_RDWR, 0o644)
	if err != nil {
		return Result{}, false, fmt.Errorf("open cache file %s: %w", cachePath, err)
	}
	defer f.Close()
	h := sha256.New()
	// Hash the bytes already on disk so the manifest reflects exactly the
	// bytes the mirror will upload, not an assumed prefix.
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, cached)); err != nil {
		return Result{}, false, err
	}
	if _, err := f.Seek(cached, io.SeekStart); err != nil {
		return Result{}, false, err
	}
	start, n, derr := src.Download(ctx, repo, revision, file, cached, io.MultiWriter(f, h))
	sum := hex.EncodeToString(h.Sum(nil))
	var ru *mirror.RangeUnsatisfiable
	switch {
	case derr == nil && start == cached:
		// range honored: appended at the right offset
		return Result{SHA256: sum, Size: cached + n, Path: cachePath}, true, nil
	case derr == nil:
		// server ignored the range (or returned an unexpected offset): the
		// appended bytes are unusable — restart from zero
		return Result{}, false, nil
	case errors.As(derr, &ru):
		if ru.HasTotal && ru.Total == cached {
			// the cached file is already the complete file
			return Result{SHA256: sum, Size: cached, Path: cachePath}, true, nil
		}
		return Result{}, false, nil
	default:
		return Result{}, false, derr
	}
}

// CheckManifest diffs a freshly computed manifest against a trusted baseline,
// keyed by repo@revision/file. It reports hash and size mismatches, entries
// missing from the fresh run, and entries not present in the baseline. An
// empty result means the fresh run matches the baseline exactly — the state
// the --check CI gate requires.
func CheckManifest(baseline, fresh *lockfile.HashManifest) []string {
	key := func(e lockfile.HashEntry) string {
		return e.Repo + "@" + e.Revision + "/" + e.File
	}
	base := make(map[string]lockfile.HashEntry, len(baseline.Entries))
	for _, e := range baseline.Entries {
		base[key(e)] = e
	}
	got := make(map[string]lockfile.HashEntry, len(fresh.Entries))
	for _, e := range fresh.Entries {
		got[key(e)] = e
	}
	var diffs []string
	for k, b := range base {
		f, ok := got[k]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("missing %s (in baseline, not re-downloaded)", k))
			continue
		}
		if b.SHA256 != f.SHA256 {
			diffs = append(diffs, fmt.Sprintf("hash mismatch %s: want %s got %s", k, b.SHA256, f.SHA256))
		} else if b.Size != f.Size {
			diffs = append(diffs, fmt.Sprintf("size mismatch %s: want %d got %d", k, b.Size, f.Size))
		}
	}
	for k := range got {
		if _, ok := base[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("unexpected %s (not in baseline)", k))
		}
	}
	sort.Strings(diffs)
	return diffs
}

// isImmutableCommitID reports whether rev is a full immutable commit id: a
// 40-character git SHA-1 or 64-character SHA-256 hex string, case-insensitive.
// Only such revisions are safe to resume across runs; a mutable ref like
// "main" or a tag can point at different bytes after an upstream change.
func isImmutableCommitID(rev string) bool {
	if len(rev) != 40 && len(rev) != 64 {
		return false
	}
	for i := 0; i < len(rev); i++ {
		c := rev[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// fieldMarker separates the repo, revision and file path groups in the cache
// layout. sanitize escapes "~" into an even-length run, so no sanitized atom
// can ever equal fieldMarker; distinct (repo, revision, file) triples cannot
// alias by shifting an atom across a field boundary, and a sanitized atom can
// never contain a separator.
const fieldMarker = "~field~"

// cachePath places each file under
// workdir/{repo}/~field~/{revision}/~field~/{file}. Each of the three fields
// is split on "/" into path atoms and every atom is sanitized separately:
// subdirectories stay real subdirectories, and a flat name like "a_b" can
// never collide with the nested layout of "a/b". The previous whole-field
// flatten mapped sanitize("a/b") and sanitize("a_b") to the same cache file,
// so the mirror received one pinned file's bytes under the other's name while
// the manifest recorded both as verified.
//
// Traversal atoms (".", "..", or empty after sanitize) are rejected with an
// error, and the cleaned result is checked to stay under the cache root. Fetch
// calls cachePath before creating any directory or truncating any file, so a
// rejected pin writes nothing outside the workdir.
func cachePath(workDir, repo, revision, file string) (string, error) {
	root := workDir
	if root == "" {
		root = os.TempDir()
	}
	root = filepath.Clean(root)

	fields := []struct{ name, value string }{
		{"repo", repo},
		{"revision", revision},
		{"file", file},
	}
	atoms := make([]string, 0, len(fields))
	for i, f := range fields {
		parts, err := fieldAtoms(f.name, f.value, repo, revision, file)
		if err != nil {
			return "", err
		}
		if i > 0 {
			atoms = append(atoms, fieldMarker)
		}
		atoms = append(atoms, parts...)
	}
	p := filepath.Join(append([]string{root}, atoms...)...)
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("cache path for %s@%s/%s escapes cache root %s", repo, revision, file, root)
	}
	return p, nil
}

// fieldAtoms splits one field on "/" and validates every atom after sanitize.
func fieldAtoms(field, value, repo, revision, file string) ([]string, error) {
	parts := strings.Split(value, "/")
	atoms := make([]string, 0, len(parts))
	for _, part := range parts {
		atom := sanitize(part)
		if atom == "" || atom == "." || atom == ".." {
			return nil, fmt.Errorf("invalid %s path component %q in %s@%s/%s", field, part, repo, revision, file)
		}
		atoms = append(atoms, atom)
	}
	return atoms, nil
}

// sanitize replaces path separators so a malicious pinned name can never
// traverse out of the cache root, and doubles "~" so the reserved field marker
// cannot be produced by a pinned name.
func sanitize(s string) string {
	s = strings.NewReplacer(string(os.PathSeparator), "_", "/", "_", "\\", "_").Replace(s)
	return strings.ReplaceAll(s, "~", "~~")
}
