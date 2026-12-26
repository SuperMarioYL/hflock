package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuperMarioYL/hflock/internal/lockfile"
	"github.com/SuperMarioYL/hflock/internal/mirror"
)

// fakeHF mimics the two HF endpoints hflock hits, keyed by
// "{repo}/resolve/{rev}/{file}" -> content. It serves both the file-tree API
// and the resolve download so a Verifier can run fully offline.
func fakeHF(t *testing.T, files map[string]string) *mirror.HFSource {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/models/", func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/api/models/")
		idx := strings.Index(p, "/tree/")
		if idx < 0 {
			http.NotFound(w, r)
			return
		}
		repo, rev := p[:idx], p[idx+len("/tree/"):]
		prefix := repo + "/resolve/" + rev + "/"
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("["))
		first := true
		for k := range files {
			if strings.HasPrefix(k, prefix) {
				if !first {
					w.Write([]byte(","))
				}
				first = false
				name := strings.TrimPrefix(k, prefix)
				w.Write([]byte(`{"type":"file","path":"` + name + `","size":` + itoa(len(files[k])) + `}`))
			}
		}
		w.Write([]byte("]"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if c, ok := files[strings.TrimPrefix(r.URL.Path, "/")]; ok {
			io.WriteString(w, c)
			return
		}
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &mirror.HFSource{Base: srv.URL, Client: srv.Client()}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func sha256Hex(t *testing.T, body string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func TestVerify_HappyPath(t *testing.T) {
	cfg := "{\"vocab\":1}"
	tok := "tokenizer"
	files := map[string]string{
		"deepseek-ai/DeepSeek-V3/resolve/v3.0/config.json": cfg,
		"Qwen/Qwen3-235B-A22B/resolve/main/config.json":    cfg,
		"Qwen/Qwen3-235B-A22B/resolve/main/tokenizer.json": tok,
	}
	src := fakeHF(t, files)
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "deepseek-ai/DeepSeek-V3", Revision: "v3.0", Files: []string{"config.json"}},
		{Repo: "Qwen/Qwen3-235B-A22B", Revision: "main", Files: []string{"config.json", "tokenizer.json"}},
	}}
	out := filepath.Join(t.TempDir(), "manifest.json")
	v := New(src)
	v.WorkDir = t.TempDir()

	m, err := v.Verify(context.Background(), lock, out)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(m.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(m.Entries))
	}
	// build a lookup by file for stable assertions
	got := map[string]lockfile.HashEntry{}
	for _, e := range m.Entries {
		got[e.Repo+"/"+e.File] = e
	}
	if e := got["deepseek-ai/DeepSeek-V3/config.json"]; e.SHA256 != sha256Hex(t, cfg) || e.Size != int64(len(cfg)) {
		t.Fatalf("deepseek config entry = %+v", e)
	}
	if e := got["Qwen/Qwen3-235B-A22B/tokenizer.json"]; e.SHA256 != sha256Hex(t, tok) {
		t.Fatalf("qwen tokenizer entry = %+v", e)
	}
	for _, e := range m.Entries {
		if e.Mirrors != nil {
			t.Fatalf("m1 must leave mirrors empty; got %v for %s", e.Mirrors, e.File)
		}
	}
	if m.LockVersion != lockfile.Version {
		t.Fatalf("lock version = %q", m.LockVersion)
	}
	if m.GeneratedAt.IsZero() {
		t.Fatalf("generated_at zero")
	}
}

func TestVerify_GlobExpanded(t *testing.T) {
	files := map[string]string{
		"deepseek-ai/DeepSeek-V3/resolve/v3.0/config.json":             "C",
		"deepseek-ai/DeepSeek-V3/resolve/v3.0/tokenizer.json":          "T",
		"deepseek-ai/DeepSeek-V3/resolve/v3.0/model-00001.safetensors": "S",
	}
	src := fakeHF(t, files)
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "deepseek-ai/DeepSeek-V3", Revision: "v3.0", Files: []string{"*.json"}},
	}}
	out := filepath.Join(t.TempDir(), "manifest.json")
	v := New(src)
	v.WorkDir = t.TempDir()

	m, err := v.Verify(context.Background(), lock, out)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(m.Entries) != 2 {
		t.Fatalf("entries = %d, want 2 (only *.json)", len(m.Entries))
	}
	for _, e := range m.Entries {
		if !strings.HasSuffix(e.File, ".json") {
			t.Fatalf("non-json leaked through glob: %q", e.File)
		}
		if e.SHA256 != sha256Hex(t, files["deepseek-ai/DeepSeek-V3/resolve/v3.0/"+e.File]) {
			t.Fatalf("hash mismatch for %q", e.File)
		}
	}
}

func TestVerify_NilLockAndSource(t *testing.T) {
	v := New(nil)
	if _, err := v.Verify(context.Background(), nil, "out.json"); err == nil {
		t.Fatal("expected error on nil lock")
	}
	v2 := New(mirror.NewHFSource())
	if _, err := v2.Verify(context.Background(), nil, "out.json"); err == nil {
		t.Fatal("expected error on nil lock")
	}
}

// rangeHF serves files with real HTTP Range semantics via http.ServeContent
// (206 partial content, 416 with Content-Range "bytes */total"), matching how
// HF's CDN answers Range requests.
func rangeHF(t *testing.T, files map[string]string, sawRange *[]string) *mirror.HFSource {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if sawRange != nil {
			if rg := r.Header.Get("Range"); rg != "" {
				*sawRange = append(*sawRange, rg)
			}
		}
		content, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "blob", time.Time{}, strings.NewReader(content))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &mirror.HFSource{Base: srv.URL, Client: srv.Client()}
}

const (
	resumeBody = "0123456789"
	// testCommit is a full 40-hex git commit id — an immutable revision, the
	// only kind of pin that may resume cached bytes across runs.
	testCommit = "0123456789abcdef0123456789abcdef01234567"
)

// prewrite places a partial (or complete) file at the exact cache path Fetch
// uses, simulating a previous interrupted download.
func prewrite(t *testing.T, workDir, repo, revision, file, content string) {
	t.Helper()
	p, err := cachePath(workDir, repo, revision, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFetchResume_CommitSHAAppendsRemainder(t *testing.T) {
	var saw []string
	src := rangeHF(t, map[string]string{"o/r/resolve/" + testCommit + "/weights.bin": resumeBody}, &saw)
	work := t.TempDir()
	prewrite(t, work, "o/r", testCommit, "weights.bin", resumeBody[:5]) // interrupted at byte 5

	res, err := Fetch(context.Background(), src, work, "o/r", testCommit, "weights.bin", true)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.SHA256 != sha256Hex(t, resumeBody) || res.Size != int64(len(resumeBody)) {
		t.Fatalf("res = %+v, want full-content hash over %d bytes", res, len(resumeBody))
	}
	if len(saw) != 1 || saw[0] != "bytes=5-" {
		t.Fatalf("range requests = %v, want a single bytes=5-", saw)
	}
}

func TestFetchResume_CommitSHAServerIgnoresRange(t *testing.T) {
	// a server that answers Range requests with the whole 200 body
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, resumeBody)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	src := &mirror.HFSource{Base: srv.URL, Client: srv.Client()}

	work := t.TempDir()
	prewrite(t, work, "o/r", testCommit, "weights.bin", resumeBody[:5])

	res, err := Fetch(context.Background(), src, work, "o/r", testCommit, "weights.bin", true)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.SHA256 != sha256Hex(t, resumeBody) || res.Size != int64(len(resumeBody)) {
		t.Fatalf("res = %+v — range-ignoring server must trigger a clean restart", res)
	}
}

func TestFetchResume_CommitSHAAlreadyComplete(t *testing.T) {
	var saw []string
	src := rangeHF(t, map[string]string{"o/r/resolve/" + testCommit + "/weights.bin": resumeBody}, &saw)
	work := t.TempDir()
	prewrite(t, work, "o/r", testCommit, "weights.bin", resumeBody) // complete cache

	res, err := Fetch(context.Background(), src, work, "o/r", testCommit, "weights.bin", true)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.SHA256 != sha256Hex(t, resumeBody) || res.Size != int64(len(resumeBody)) {
		t.Fatalf("res = %+v", res)
	}
	// the server must have answered exactly one 416 (bytes=10- is
	// unsatisfiable for a 10-byte file) — no body bytes were re-downloaded
	if len(saw) != 1 || saw[0] != "bytes=10-" {
		t.Fatalf("range requests = %v, want a single bytes=10-", saw)
	}
}

// A 64-hex SHA-256 commit id and an uppercase SHA-1 commit id are both
// immutable pins and keep the Range-resume path.
func TestFetchResume_SHA256AndUppercaseCommitIDs(t *testing.T) {
	sha256Rev := strings.Repeat("abcdef0123456789", 4) // 64 hex characters
	for _, rev := range []string{sha256Rev, strings.ToUpper(testCommit)} {
		var saw []string
		src := rangeHF(t, map[string]string{"o/r/resolve/" + rev + "/weights.bin": resumeBody}, &saw)
		work := t.TempDir()
		prewrite(t, work, "o/r", rev, "weights.bin", resumeBody[:5])

		res, err := Fetch(context.Background(), src, work, "o/r", rev, "weights.bin", true)
		if err != nil {
			t.Fatalf("Fetch(%s): %v", rev, err)
		}
		if res.SHA256 != sha256Hex(t, resumeBody) || res.Size != int64(len(resumeBody)) {
			t.Fatalf("rev %s: res = %+v", rev, res)
		}
		if len(saw) != 1 || saw[0] != "bytes=5-" {
			t.Fatalf("rev %s: range requests = %v, want bytes=5-", rev, saw)
		}
	}
}

// A mutable revision (branch or tag) must never reuse cached bytes: an
// upstream change can make the cached file stale or turn a partial prefix into
// a hybrid. Fetch ignores/truncates the cache and issues no Range request, so
// the recorded hash always reflects the current upstream rendition.
func TestFetchResume_MutableRevisionFetchesFresh(t *testing.T) {
	stale := "oldbytes-0123456789"
	current := "newbytes-9876543210"
	if len(stale) != len(current) {
		t.Fatalf("test setup: stale and current must have equal length")
	}
	for _, rev := range []string{"main", "v3.0"} {
		for _, cached := range []string{stale, stale[:7]} {
			var saw []string
			src := rangeHF(t, map[string]string{"o/r/resolve/" + rev + "/weights.bin": current}, &saw)
			work := t.TempDir()
			prewrite(t, work, "o/r", rev, "weights.bin", cached)

			res, err := Fetch(context.Background(), src, work, "o/r", rev, "weights.bin", true)
			if err != nil {
				t.Fatalf("Fetch(%s, cached %q): %v", rev, cached, err)
			}
			if res.SHA256 != sha256Hex(t, current) || res.Size != int64(len(current)) {
				t.Fatalf("rev %s cached %q: res = %+v, want current upstream bytes", rev, cached, res)
			}
			if len(saw) != 0 {
				t.Fatalf("rev %s cached %q: mutable revision sent Range request(s) %v", rev, cached, saw)
			}
		}
	}
}

func TestIsImmutableCommitID(t *testing.T) {
	cases := []struct {
		rev  string
		want bool
	}{
		{testCommit, true},
		{strings.ToUpper(testCommit), true},
		{strings.Repeat("a", 64), true},
		{"", false},
		{"main", false},
		{"v3.0", false},
		{testCommit[:39], false},
		{testCommit + "0", false},
		{testCommit[:39] + "g", false},
		{strings.Repeat("a", 63), false},
		{strings.Repeat("a", 64) + " ", false},
	}
	for _, c := range cases {
		if got := isImmutableCommitID(c.rev); got != c.want {
			t.Errorf("isImmutableCommitID(%q) = %v, want %v", c.rev, got, c.want)
		}
	}
}

func TestFetch_FreshTruncatesStaleCache(t *testing.T) {
	src := fakeHF(t, map[string]string{"o/r/resolve/main/weights.bin": resumeBody})
	work := t.TempDir()
	prewrite(t, work, "o/r", "main", "weights.bin", "XXXXX") // stale cache

	res, err := Fetch(context.Background(), src, work, "o/r", "main", "weights.bin", false)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.SHA256 != sha256Hex(t, resumeBody) || res.Size != int64(len(resumeBody)) {
		t.Fatalf("res = %+v — fresh fetch must not trust stale cache", res)
	}
}

// Regression test for the v0.2.0 defect where cachePath flattened "/" to "_",
// so two different pinned files ("sub/model.bin" and "sub_model.bin") shared
// one cache file: the mirror received one file's bytes under the other's name
// while the manifest recorded both as verified. Distinct (repo, revision,
// file) triples must map to distinct cache paths.
func TestCachePath_DistinctFilesDistinctPaths(t *testing.T) {
	cases := [][3]string{
		{"o/r", "main", "sub/model.bin"},
		{"o/r", "main", "sub_model.bin"},
		{"o/r", "main", "model.bin"},
		{"o_r", "main", "model.bin"}, // a repo id that flattens identically must not collide either
		{"o/r", "dev/foo", "model.bin"},
		{"o/r", "dev_foo", "model.bin"}, // a branch id that flattens identically
	}
	work := t.TempDir()
	seen := map[string][3]string{}
	for _, c := range cases {
		p, err := cachePath(work, c[0], c[1], c[2])
		if err != nil {
			t.Fatalf("cachePath(%v): %v", c, err)
		}
		if prev, dup := seen[p]; dup {
			t.Fatalf("cache collision: %v and %v both map to %q", prev, c, p)
		}
		seen[p] = c
	}
	// subdirectories stay real directories: "sub/model.bin" is nested, not flattened
	p, err := cachePath("w", "o/r", "main", "sub/model.bin")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filepath.ToSlash(p), "w/o/r/~field~/main/~field~/sub/model.bin") {
		t.Fatalf("cachePath(sub/model.bin) = %q, want a nested sub/ directory", p)
	}
}

func TestCachePathRejectsDotDot(t *testing.T) {
	work := t.TempDir()
	cases := [][3]string{
		{"o/r", "main", "../../../../victim.txt"},
		{"o/r", "main", "sub/../model.bin"},
		{"o/r", "main", "./model.bin"},
		{"o/r", "main", "."},
		{"o/r", "main", ".."},
		{"o/r", "main", ""},
		{"o/r", "main", "sub//model.bin"},
		{"o/r", "main", "sub/"},
		{"o/r", "..", "model.bin"},
		{"o/r", "", "model.bin"},
		{"o/../r", "main", "model.bin"},
		{"", "main", "model.bin"},
	}
	for _, c := range cases {
		p, err := cachePath(work, c[0], c[1], c[2])
		if err == nil {
			t.Fatalf("cachePath(%q, %q, %q) = %q, want rejection", c[0], c[1], c[2], p)
		}
	}
}

func TestCachePathDistinctTriples(t *testing.T) {
	work := t.TempDir()
	triples := [][3]string{
		{"o/r", "main", "sub/model.bin"},
		{"o/r", "main", "sub_model.bin"},
		{"o/r", "main", "x"},
		{"o", "r", "main/x"},
		{"o/r", "feature/x", "y"},
		{"o/r", "feature", "x/y"},
		{"o/r", "main", "~field~/x"},
	}
	seen := make(map[string][3]string, len(triples))
	for _, c := range triples {
		p, err := cachePath(work, c[0], c[1], c[2])
		if err != nil {
			t.Fatalf("cachePath(%v): %v", c, err)
		}
		rel, err := filepath.Rel(work, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("cachePath(%v) = %q escapes workdir %q (rel %q, err %v)", c, p, work, rel, err)
		}
		if prev, dup := seen[p]; dup {
			t.Fatalf("cache collision: %v and %v both map to %q", prev, c, p)
		}
		seen[p] = c
	}
}

// A traversal pin must be rejected before any file is created or truncated,
// leaving files outside the cache root untouched. Ordinary and nested pins
// still cache under the workdir with correct hashes and sizes.
func TestFetchDotDotEscapeRejected(t *testing.T) {
	parent := t.TempDir()
	victim := filepath.Join(parent, "victim.txt")
	const original = "do not touch"
	if err := os.WriteFile(victim, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(parent, "cache")
	src := fakeHF(t, map[string]string{
		"o/r/resolve/main/victim.txt":    "plain",
		"o/r/resolve/main/sub/model.bin": "nested",
	})
	for _, resume := range []bool{false, true} {
		if _, err := Fetch(context.Background(), src, work, "o/r", "main", "../../../../victim.txt", resume); err == nil {
			t.Fatalf("resume=%v: Fetch accepted a traversal path", resume)
		}
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("victim.txt = %q, want untouched %q", got, original)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "victim.txt" {
		t.Fatalf("traversal pin created entries outside workdir: %v", entries)
	}

	for _, c := range []struct {
		file string
		want string
	}{{"victim.txt", "plain"}, {"sub/model.bin", "nested"}} {
		res, err := Fetch(context.Background(), src, work, "o/r", "main", c.file, false)
		if err != nil {
			t.Fatalf("Fetch(%s): %v", c.file, err)
		}
		if res.SHA256 != sha256Hex(t, c.want) || res.Size != int64(len(c.want)) {
			t.Fatalf("Fetch(%s) = %+v", c.file, res)
		}
		rel, err := filepath.Rel(work, res.Path)
		if err != nil || strings.HasPrefix(rel, "..") {
			t.Fatalf("Fetch(%s) cached outside workdir: %q (rel %q, err %v)", c.file, res.Path, rel, err)
		}
	}
}

// Two pins over the same physical (repo, revision, file) must share one
// download and one manifest row; the previous code fetched and recorded the
// file once per pin.
func TestVerifyDedupesSharedFileIdentity(t *testing.T) {
	const cfg = `{"model_type":"dedupe"}`
	var mu sync.Mutex
	resolveGets := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/models/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"type":"file","path":"config.json","size":` + itoa(len(cfg)) + `}]`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/o/r/resolve/main/config.json" {
			mu.Lock()
			resolveGets++
			mu.Unlock()
			io.WriteString(w, cfg)
			return
		}
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	src := &mirror.HFSource{Base: srv.URL, Client: srv.Client()}

	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"*.json"}},
		{Repo: "o/r", Revision: "main", Files: []string{"config.json"}},
	}}
	out := filepath.Join(t.TempDir(), "manifest.json")
	v := New(src)
	v.WorkDir = t.TempDir()
	m, err := v.Verify(context.Background(), lock, out)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if resolveGets != 1 {
		t.Fatalf("resolve GETs = %d, want 1 (shared file downloaded once)", resolveGets)
	}
	if len(m.Entries) != 1 {
		t.Fatalf("entries = %d, want 1: %+v", len(m.Entries), m.Entries)
	}
	e := m.Entries[0]
	if e.Repo != "o/r" || e.Revision != "main" || e.File != "config.json" ||
		e.SHA256 != sha256Hex(t, cfg) || e.Size != int64(len(cfg)) {
		t.Fatalf("entry = %+v", e)
	}
}

// End-to-end guard for the same defect: two pins whose old flat cache paths
// collided must hash and (via a recording target) upload their own bytes.
func TestFetch_CollidingNamesStayIndependent(t *testing.T) {
	subBody := "SUBDIR-CONTENT-0000000000000000000000"
	flatBody := "FLAT-CONTENT-111111111111111111111111"
	src := fakeHF(t, map[string]string{
		"o/r/resolve/main/sub/model.bin": subBody,
		"o/r/resolve/main/sub_model.bin": flatBody,
	})
	work := t.TempDir()
	for _, c := range []struct {
		file string
		want string
	}{{"sub/model.bin", subBody}, {"sub_model.bin", flatBody}} {
		res, err := Fetch(context.Background(), src, work, "o/r", "main", c.file, true)
		if err != nil {
			t.Fatalf("Fetch %s: %v", c.file, err)
		}
		if res.SHA256 != sha256Hex(t, c.want) {
			t.Fatalf("Fetch %s sha = %s, want hash of its own bytes", c.file, res.SHA256)
		}
	}
}
