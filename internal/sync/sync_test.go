package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/SuperMarioYL/hflock/internal/lockfile"
	"github.com/SuperMarioYL/hflock/internal/mirror"
	"github.com/SuperMarioYL/hflock/internal/verify"
)

// fakeHF mimics the two HF endpoints hflock hits, keyed by
// "{repo}/resolve/{rev}/{file}" -> content (same shape as the verify tests').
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
				w.Write([]byte(`{"type":"file","path":"` + strings.TrimPrefix(k, prefix) + `","size":` + itoa(len(files[k])) + `}`))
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

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// mockModelScope is the minimal ModelScope surface sync needs: repo exists,
// LFS blobs already present (batch returns no upload action), commit accepted.
func mockModelScope(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/models/"):
			io.WriteString(w, `{"Code":200,"Data":{}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/info/lfs/objects/batch"):
			io.WriteString(w, `{"Code":200,"Data":{"objects":[]}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/commit/master"):
			io.WriteString(w, `{"Code":200,"Data":{"CommitId":"c"}}`)
		default:
			t.Errorf("unexpected modelscope request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestSyncRun_MirrorsAndManifest(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not in PATH")
	}
	files := map[string]string{
		"o/r/resolve/main/config.json":             "C1",
		"o/r/resolve/main/model-00001.safetensors": "S1",
		"q/s/resolve/main/config.json":             "C2",
	}
	src := fakeHF(t, files)
	work := t.TempDir()
	giteeBase := t.TempDir() // local bare repos stand in for ai.gitee.com
	for _, repo := range []string{"o/r.git", "q/s.git"} {
		parts := strings.Split(repo, "/")
		if err := os.MkdirAll(filepath.Join(giteeBase, parts[0]), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "init", "--bare", filepath.Join(giteeBase, parts[0], parts[1]))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init --bare: %v: %s", err, out)
		}
	}
	targets := []mirror.Target{
		&mirror.GiteeTarget{Base: giteeBase, CloneRoot: filepath.Join(work, "gitee-ai")},
		&mirror.ModelScopeTarget{Base: mockModelScope(t), Token: "t"},
	}
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"config.json", "model-00001.safetensors"}},
		{Repo: "q/s", Revision: "main", Files: []string{"config.json"}},
	}}
	out := filepath.Join(work, "manifest.json")

	r := Runner{Source: src, Targets: targets, WorkDir: work, Concurrency: 2}
	m, err := r.Run(context.Background(), lock, out)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(m.Entries))
	}
	byKey := map[string]lockfile.HashEntry{}
	for _, e := range m.Entries {
		byKey[e.Repo+"/"+e.File] = e
	}
	e := byKey["o/r/config.json"]
	if e.SHA256 != sha256Hex("C1") || e.Size != 2 {
		t.Fatalf("o/r config entry = %+v", e)
	}
	if len(e.Mirrors) != 2 || e.Mirrors[0] != "gitee-ai:o/r" || e.Mirrors[1] != "modelscope:o/r" {
		t.Fatalf("mirrors = %v", e.Mirrors)
	}
	if e := byKey["q/s/config.json"]; len(e.Mirrors) != 2 || e.Mirrors[0] != "gitee-ai:q/s" {
		t.Fatalf("q/s mirrors = %v", e.Mirrors)
	}

	// manifest file parses and carries the mirrors
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
	var round lockfile.HashManifest
	if err := json.Unmarshal(b, &round); err != nil {
		t.Fatalf("manifest unmarshal: %v", err)
	}
	if len(round.Entries) != 3 {
		t.Fatalf("round-trip entries = %d", len(round.Entries))
	}

	// the gitee stand-in actually received the bytes
	workspace := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = workspace
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("clone", filepath.Join(giteeBase, "o", "r.git"), filepath.Join(workspace, "o-r"))
	got, err := os.ReadFile(filepath.Join(workspace, "o-r", "config.json"))
	if err != nil || string(got) != "C1" {
		t.Fatalf("gitee bytes = %q err %v", got, err)
	}
}

func TestSyncRun_ConcurrencySmoke(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 5; i++ {
		files[fmt.Sprintf("o/r/resolve/main/f%d.bin", i)] = strings.Repeat(string(rune('a'+i)), 100+i)
	}
	src := fakeHF(t, files)
	work := t.TempDir()
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"f0.bin", "f1.bin", "f2.bin", "f3.bin", "f4.bin"}},
	}}
	// no targets: upload phase is a no-op; the concurrent fetch is the subject
	r := Runner{Source: src, WorkDir: work, Concurrency: 2}
	m, err := r.Run(context.Background(), lock, filepath.Join(work, "manifest.json"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.Entries) != 5 {
		t.Fatalf("entries = %d, want 5", len(m.Entries))
	}
	for _, e := range m.Entries {
		if e.SHA256 != sha256Hex(files["o/r/resolve/main/"+e.File]) {
			t.Fatalf("hash mismatch for %s", e.File)
		}
		if e.Mirrors != nil {
			t.Fatalf("no targets configured — mirrors must be empty: %v", e.Mirrors)
		}
	}
}

func TestSyncRun_UploadFailureFails(t *testing.T) {
	files := map[string]string{"o/r/resolve/main/config.json": "C"}
	src := fakeHF(t, files)
	work := t.TempDir()
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"config.json"}},
	}}
	// ModelScope without a token fails fast — the sync must surface it
	r := Runner{Source: src, WorkDir: work, Targets: []mirror.Target{&mirror.ModelScopeTarget{}}}
	_, err := r.Run(context.Background(), lock, filepath.Join(work, "manifest.json"))
	if err == nil || !strings.Contains(err.Error(), "upload o/r to modelscope") {
		t.Fatalf("err = %v, want upload failure naming repo and target", err)
	}
}

// recordingTarget captures the bytes a mirror would receive, per repo-relative
// path — the observable half of the cache-collision defect.
type recordingTarget struct {
	got map[string][]byte
}

func (r *recordingTarget) Name() string                { return "recording" }
func (r *recordingTarget) MirrorID(repo string) string { return "recording:" + repo }
func (r *recordingTarget) RepoURL(repo string) string  { return "recording:" + repo }
func (r *recordingTarget) UploadRepo(ctx context.Context, repo, revision string, files map[string]string) error {
	for rel, local := range files {
		b, err := os.ReadFile(local)
		if err != nil {
			return err
		}
		r.got[repo+"/"+rel] = b
	}
	return nil
}

// Regression test for the v0.2.0 cache-path collision: cachePath flattened
// "/" to "_", so "sub/model.bin" and "sub_model.bin" shared one cache file and
// the mirror received one file's bytes under the other's name while the
// manifest recorded both as verified. Each pin must now keep its own bytes.
func TestSyncRun_CachePathCollisionUploadsCorrectBytes(t *testing.T) {
	subContent := "SUBDIR-BYTES-0000000000000000000000000000"
	flatContent := "FLAT-BYTES-111111111111111111111111111111"
	files := map[string]string{
		"o/r/resolve/main/sub/model.bin": subContent,
		"o/r/resolve/main/sub_model.bin": flatContent,
	}
	src := fakeHF(t, files)
	work := t.TempDir()
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"sub/model.bin", "sub_model.bin"}},
	}}
	rec := &recordingTarget{got: map[string][]byte{}}
	r := Runner{Source: src, Targets: []mirror.Target{rec}, WorkDir: work, Concurrency: 1}
	m, err := r.Run(context.Background(), lock, filepath.Join(work, "manifest.json"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	byFile := map[string]lockfile.HashEntry{}
	for _, e := range m.Entries {
		byFile[e.File] = e
	}
	if e := byFile["sub/model.bin"]; e.SHA256 != sha256Hex(subContent) {
		t.Fatalf("manifest sha for sub/model.bin = %s, want its own content's hash", e.SHA256)
	}
	if e := byFile["sub_model.bin"]; e.SHA256 != sha256Hex(flatContent) {
		t.Fatalf("manifest sha for sub_model.bin = %s, want its own content's hash", e.SHA256)
	}
	if got := string(rec.got["o/r/sub/model.bin"]); got != subContent {
		t.Fatalf("mirror received wrong bytes for sub/model.bin: %q", got)
	}
	if got := string(rec.got["o/r/sub_model.bin"]); got != flatContent {
		t.Fatalf("mirror received wrong bytes for sub_model.bin: %q", got)
	}
}

// Regression test for the v0.3.0 duplicate-identity defect: sync built one job
// per (weight, expanded file) with no dedupe, so a file covered by two pins was
// downloaded twice — concurrently when the limit allowed — into one cache path,
// and the manifest recorded the same physical file twice.
func TestSyncRun_DedupesSharedFileIdentity(t *testing.T) {
	var downloads atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/api/models/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/tree/") {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `[{"type":"file","path":"config.json","size":5},`+
			`{"type":"file","path":"generation_config.json","size":5}]`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		io.WriteString(w, "BYTES")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// two pins over one repo@revision: the glob already covers config.json
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"*.json"}},
		{Repo: "o/r", Revision: "main", Files: []string{"config.json"}},
	}}
	work := t.TempDir()
	r := Runner{Source: &mirror.HFSource{Base: srv.URL, Client: srv.Client()}, WorkDir: work, Concurrency: 2}
	m, err := r.Run(context.Background(), lock, filepath.Join(work, "manifest.json"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := downloads.Load(); n != 2 {
		t.Fatalf("downloads = %d, want 2 (one per physical file, not one per pin)", n)
	}
	keys := map[string]bool{}
	for _, e := range m.Entries {
		k := e.Repo + "@" + e.Revision + "/" + e.File
		if keys[k] {
			t.Fatalf("duplicate manifest entry for one physical file: %s", k)
		}
		keys[k] = true
	}
	if len(m.Entries) != 2 {
		t.Fatalf("entries = %d, want 2 unique files", len(m.Entries))
	}
}

// Regression test for the v0.4.0 multi-revision mirror overwrite: both mirror
// targets store one revision per repo (Gitee pushes one clone HEAD, ModelScope
// commits to master), so a second revision of the same repo overwrote the
// first at mirror HEAD while the manifest recorded both as mirrored. sync must
// reject the lockfile before downloading or uploading anything; verify (no
// mirrors) still processes it.
func TestSyncRejectsMultiRevisionMirror(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{
		"o/r/resolve/v1/config.json": "V1",
		"o/r/resolve/v2/config.json": "V2",
	}
	src := fakeHF(t, files)
	work := t.TempDir()
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "v1", Files: []string{"config.json"}},
		{Repo: "o/r", Revision: "v2", Files: []string{"config.json"}},
	}}
	rec := &recordingTarget{got: map[string][]byte{}}
	out := filepath.Join(work, "manifest.json")
	r := Runner{Source: src, Targets: []mirror.Target{rec}, WorkDir: work}
	_, err := r.Run(ctx, lock, out)
	if err == nil {
		t.Fatalf("sync must reject a repo pinned at multiple revisions")
	}
	for _, want := range []string{"o/r", "v1", "v2"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q must name %q", err, want)
		}
	}
	if len(rec.got) != 0 {
		t.Fatalf("mirror received files before rejection: %v", rec.got)
	}
	if _, statErr := os.Stat(out); statErr == nil {
		t.Fatalf("manifest was written despite rejection")
	}

	// verify without mirrors still accepts and processes the multi-revision lockfile
	v := &verify.Verifier{Source: src, WorkDir: t.TempDir()}
	vm, err := v.Verify(ctx, lock, filepath.Join(t.TempDir(), "verify-manifest.json"))
	if err != nil {
		t.Fatalf("verify must still accept a multi-revision lockfile: %v", err)
	}
	if len(vm.Entries) != 2 {
		t.Fatalf("verify entries = %d, want 2", len(vm.Entries))
	}

	// control: single revision with two weights over the same repo syncs
	ctrlFiles := map[string]string{
		"o/r/resolve/main/config.json": "C",
		"o/r/resolve/main/model.bin":   "M",
	}
	ctrlSrc := fakeHF(t, ctrlFiles)
	ctrlLock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"config.json"}},
		{Repo: "o/r", Revision: "main", Files: []string{"model.bin"}},
	}}
	ctrlRec := &recordingTarget{got: map[string][]byte{}}
	ctrlWork := t.TempDir()
	cm, err := (&Runner{Source: ctrlSrc, Targets: []mirror.Target{ctrlRec}, WorkDir: ctrlWork}).
		Run(ctx, ctrlLock, filepath.Join(ctrlWork, "manifest.json"))
	if err != nil {
		t.Fatalf("single-revision control sync: %v", err)
	}
	if len(cm.Entries) != 2 {
		t.Fatalf("control entries = %d, want 2", len(cm.Entries))
	}
	for _, e := range cm.Entries {
		if len(e.Mirrors) != 1 || e.Mirrors[0] != "recording:o/r" {
			t.Fatalf("control mirrors for %s = %v", e.File, e.Mirrors)
		}
	}
	if string(ctrlRec.got["o/r/config.json"]) != "C" || string(ctrlRec.got["o/r/model.bin"]) != "M" {
		t.Fatalf("control mirror bytes = %v", ctrlRec.got)
	}
}

// mutableHFState is the upstream content of a mutable ref ("main") plus an
// optional switch that interrupts the response mid-body.
type mutableHFState struct {
	mu          sync.Mutex
	content     string
	failPartial bool
}

func (s *mutableHFState) set(c string) {
	s.mu.Lock()
	s.content = c
	s.mu.Unlock()
}

func (s *mutableHFState) setFailPartial(f bool) {
	s.mu.Lock()
	s.failPartial = f
	s.mu.Unlock()
}

func (s *mutableHFState) snapshot() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.content, s.failPartial
}

// newMutableHF serves o/r@main/model.bin from state and supports Range
// requests, recording how many Range requests arrive.
func newMutableHF(t *testing.T, state *mutableHFState, rangeRequests *atomic.Int64) *mirror.HFSource {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/resolve/main/model.bin") {
			http.NotFound(w, r)
			return
		}
		content, failPartial := state.snapshot()
		if failPartial {
			// Declare the full length and stop after half: the client sees an
			// interrupted download and leaves a partial cache file behind.
			w.Header().Set("Content-Length", strconv.Itoa(len(content)))
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(content[:len(content)/2]))
			return
		}
		if rng := r.Header.Get("Range"); rng != "" {
			rangeRequests.Add(1)
			start, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-"))
			if err != nil || start < 0 || start >= len(content) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(content)-1, len(content)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write([]byte(content[start:]))
			return
		}
		w.Write([]byte(content))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &mirror.HFSource{Base: srv.URL, Client: srv.Client()}
}

func findCachedFile(t *testing.T, root, name string) string {
	t.Helper()
	var found string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == name {
			found = path
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if found == "" {
		t.Fatalf("no cached file named %s under %s", name, root)
	}
	return found
}

// Regression test for the v0.4.0 stale/hybrid resume defect on the sync path:
// with a persistent workdir and a Range-capable HF fixture pinning the mutable
// ref "main", sync must never reuse cached bytes from another upstream
// rendition — stale complete caches, stale partial prefixes and interrupted
// partial downloads must all yield the current upstream bytes.
func TestSyncResumeStaleMutableRef(t *testing.T) {
	ctx := context.Background()
	lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"model.bin"}},
	}}
	oldBody := "OLD-" + strings.Repeat("a", 20)
	newBody := "NEW-" + strings.Repeat("b", 20) // same length as oldBody
	newLong := "NEW-" + strings.Repeat("z", 29)

	t.Run("stale complete cache", func(t *testing.T) {
		state := &mutableHFState{content: oldBody}
		var ranges atomic.Int64
		src := newMutableHF(t, state, &ranges)
		work := t.TempDir()
		rec := &recordingTarget{got: map[string][]byte{}}
		r := Runner{Source: src, Targets: []mirror.Target{rec}, WorkDir: work, Concurrency: 1}
		if _, err := r.Run(ctx, lock, filepath.Join(work, "m1.json")); err != nil {
			t.Fatalf("first sync: %v", err)
		}

		state.set(newBody)
		rec.got = map[string][]byte{}
		m, err := r.Run(ctx, lock, filepath.Join(work, "m2.json"))
		if err != nil {
			t.Fatalf("second sync: %v", err)
		}
		if len(m.Entries) != 1 || m.Entries[0].SHA256 != sha256Hex(newBody) || m.Entries[0].Size != int64(len(newBody)) {
			t.Fatalf("manifest entry = %+v, want current upstream %s size %d", m.Entries, sha256Hex(newBody), len(newBody))
		}
		if got := string(rec.got["o/r/model.bin"]); got != newBody {
			t.Fatalf("uploaded bytes = %q, want current upstream %q", got, newBody)
		}
		if n := ranges.Load(); n != 0 {
			t.Fatalf("mutable ref sent %d Range request(s), want 0", n)
		}
	})

	t.Run("stale partial prefix", func(t *testing.T) {
		state := &mutableHFState{content: oldBody}
		var ranges atomic.Int64
		src := newMutableHF(t, state, &ranges)
		work := t.TempDir()
		rec := &recordingTarget{got: map[string][]byte{}}
		r := Runner{Source: src, Targets: []mirror.Target{rec}, WorkDir: work, Concurrency: 1}
		if _, err := r.Run(ctx, lock, filepath.Join(work, "m1.json")); err != nil {
			t.Fatalf("first sync: %v", err)
		}
		cached := findCachedFile(t, work, "model.bin")
		if err := os.WriteFile(cached, []byte(oldBody[:len(oldBody)/2]), 0o644); err != nil {
			t.Fatalf("truncate cache: %v", err)
		}

		state.set(newLong)
		rec.got = map[string][]byte{}
		m, err := r.Run(ctx, lock, filepath.Join(work, "m2.json"))
		if err != nil {
			t.Fatalf("second sync: %v", err)
		}
		if len(m.Entries) != 1 || m.Entries[0].SHA256 != sha256Hex(newLong) || m.Entries[0].Size != int64(len(newLong)) {
			t.Fatalf("manifest entry = %+v, want current upstream %s size %d", m.Entries, sha256Hex(newLong), len(newLong))
		}
		if got := string(rec.got["o/r/model.bin"]); got != newLong {
			t.Fatalf("uploaded bytes = %q, want current upstream %q", got, newLong)
		}
		if n := ranges.Load(); n != 0 {
			t.Fatalf("mutable ref sent %d Range request(s), want 0", n)
		}
	})

	t.Run("interrupted partial download then upstream change", func(t *testing.T) {
		state := &mutableHFState{content: oldBody, failPartial: true}
		var ranges atomic.Int64
		src := newMutableHF(t, state, &ranges)
		work := t.TempDir()
		rec := &recordingTarget{got: map[string][]byte{}}
		r := Runner{Source: src, Targets: []mirror.Target{rec}, WorkDir: work, Concurrency: 1}
		if _, err := r.Run(ctx, lock, filepath.Join(work, "m1.json")); err == nil {
			t.Fatalf("interrupted download must fail the sync")
		}
		cached := findCachedFile(t, work, "model.bin")
		if info, err := os.Stat(cached); err != nil || info.Size() >= int64(len(oldBody)) {
			t.Fatalf("expected a partial cache file, size=%v err=%v", info, err)
		}

		state.setFailPartial(false)
		state.set(newLong)
		rec.got = map[string][]byte{}
		m, err := r.Run(ctx, lock, filepath.Join(work, "m2.json"))
		if err != nil {
			t.Fatalf("second sync: %v", err)
		}
		if len(m.Entries) != 1 || m.Entries[0].SHA256 != sha256Hex(newLong) || m.Entries[0].Size != int64(len(newLong)) {
			t.Fatalf("manifest entry = %+v, want current upstream %s size %d", m.Entries, sha256Hex(newLong), len(newLong))
		}
		if got := string(rec.got["o/r/model.bin"]); got != newLong {
			t.Fatalf("uploaded bytes = %q, want current upstream %q", got, newLong)
		}
		if n := ranges.Load(); n != 0 {
			t.Fatalf("mutable ref sent %d Range request(s), want 0", n)
		}
	})
}

// Regression test for the v0.4.0 cache-path traversal defect on the sync path:
// a pinned file path containing ".." atoms used to escape the workdir or alias
// a sibling pin; sync must fail before uploading, record no mirror claim and
// leave files outside WorkDir untouched.
func TestSyncDotDotRejected(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{
		"o/r/resolve/main/model.bin":     "MODEL",
		"o/r/resolve/main/sub/model.bin": "SUBMODEL",
		"o/r/resolve/main/victim.txt":    "VICTIM",
	}
	src := fakeHF(t, files)
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(root, "victim.txt")
	const orig = "DO NOT TOUCH"
	if err := os.WriteFile(victim, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		files []string
	}{
		{"parent traversal", []string{"../../../../victim.txt"}},
		{"dotdot alias", []string{"sub/../model.bin", "model.bin"}},
	}
	for i, c := range cases {
		lock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
			{Repo: "o/r", Revision: "main", Files: c.files},
		}}
		rec := &recordingTarget{got: map[string][]byte{}}
		out := filepath.Join(work, fmt.Sprintf("reject-%d.json", i))
		_, err := (&Runner{Source: src, Targets: []mirror.Target{rec}, WorkDir: work}).
			Run(ctx, lock, out)
		if err == nil {
			t.Fatalf("%s: sync must reject the lockfile", c.name)
		}
		if len(rec.got) != 0 {
			t.Fatalf("%s: mirror received files before rejection: %v", c.name, rec.got)
		}
		if _, statErr := os.Stat(out); statErr == nil {
			t.Fatalf("%s: manifest written despite rejection", c.name)
		}
		got, readErr := os.ReadFile(victim)
		if readErr != nil || string(got) != orig {
			t.Fatalf("%s: victim.txt changed: %q err %v", c.name, got, readErr)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("unexpected entries beside work/ and victim.txt: %v", entries)
	}

	// control: plain and nested pins still cache under WorkDir with correct hashes
	controlWork := t.TempDir()
	controlLock := &lockfile.WeightLock{Version: lockfile.Version, Weights: []lockfile.PinnedWeight{
		{Repo: "o/r", Revision: "main", Files: []string{"victim.txt", "sub/model.bin"}},
	}}
	m, err := (&Runner{Source: src, WorkDir: controlWork}).
		Run(ctx, controlLock, filepath.Join(controlWork, "manifest.json"))
	if err != nil {
		t.Fatalf("control sync: %v", err)
	}
	if len(m.Entries) != 2 {
		t.Fatalf("control entries = %d, want 2", len(m.Entries))
	}
	want := map[string]string{"victim.txt": "VICTIM", "sub/model.bin": "SUBMODEL"}
	for _, e := range m.Entries {
		if e.SHA256 != sha256Hex(want[e.File]) || e.Size != int64(len(want[e.File])) {
			t.Fatalf("control entry %s = %+v", e.File, e)
		}
	}
	_ = findCachedFile(t, controlWork, "victim.txt")
	_ = findCachedFile(t, controlWork, "model.bin")
}
