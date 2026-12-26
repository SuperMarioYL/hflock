# Changelog

All notable changes to hflock are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.5.0] - 2026-12-27

### Fixed

- Cross-run resume now applies only to immutable full commit-sha pins (40-hex
  git SHA-1 or 64-hex SHA-256). Mutable refs such as `main` or tags are fetched
  fresh each run with no Range request, so a persistent workdir can no longer
  reuse a stale complete cache or append new downloaded bytes to an old partial
  prefix — bytes a mirror would otherwise upload and the manifest record as
  verified. `verify` keeps its always-fresh behavior.
- `cachePath` rejects `.`, `..` and empty path atoms and verifies the result
  stays under the cache root, and separates repo/revision/file groups with a
  reserved marker, so a pinned file path can no longer escape the workdir,
  overwrite arbitrary files, or alias another pin (`sub/../model.bin` vs
  `model.bin`, or a group-boundary collision).
- Gitee AI sync confirms the remote received the commit before returning success.
  After a failed push (network, auth, rejecting pre-receive hook, remote
  divergence) the next identical upload saw a clean worktree and returned nil
  without pushing, so sync recorded a mirror for bytes the remote never had.
- `hflock sync` rejects a lockfile that pins one repo at more than one revision
  before downloading or uploading anything. Both mirror targets store one
  revision per repo, so the second upload used to overwrite the first at mirror
  HEAD while the manifest claimed both as mirrored. `verify` still processes
  multi-revision lockfiles.
- `hflock verify` downloads and records a shared file once per physical
  (repo, revision, file) identity, matching `sync` and the README contract;
  overlapping pins no longer produce duplicate manifest rows.

### Changed

- README.md and README.en.md state the immutable-commit resume rule and the
  single-revision-per-repo mirror rule; the website metadata is refreshed for
  v0.5.0.
- The offline demo now runs the full init → sync → verify --check → list flow
  against local Hugging Face, Gitee AI and ModelScope stand-ins
  (`examples/demo_env.py`). `docs/demo.tape`, `assets/demo.gif` and
  `assets/demo.cast` are re-recorded from that flow, and
  `docs/demo-results.json` records its command and output. `hflock sync --help`
  states the immutable-commit resume rule.

## [0.4.0] - 2026-11-23

### Fixed

- `hflock verify --check` no longer reads its baseline from the file the same
  run writes. With the documented flags (`--check weights.lock.manifest.json`
  and no `--manifest`) the fresh manifest overwrote the baseline and was then
  diffed against itself, so the CI gate always passed and the trusted record
  was destroyed. The baseline is now read before the fresh manifest is written,
  and a `--check`/`--manifest` collision is refused with an error naming both
  paths.
- `hflock sync` fetches and records each file once per (repo, revision, file)
  identity. Two pins covering the same file used to download it twice — in
  parallel, into one cache file — and wrote duplicate manifest rows.
- Gitee AI clones keep the owner/name layout instead of flattening the repo id.
  Two repos whose flattened names collided (`o/a_b` and `o_a/b`) shared a clone
  directory, so the second upload pushed its files into the first repo's mirror
  and reported success.
- `hflock init` validates the pin set at the revision it pins: a glob that
  matches nothing now fails at init instead of producing a lockfile that only
  fails in the next verify/sync run, and the file lists are enumerated at the
  resolved commit rather than the moving ref.

### Changed

- The READMEs no longer claim that verify never diffs a baseline; both locales
  describe the shipped `--check` contract, including the never-overwrite rule.

## [0.3.0] - 2026-10-20

### Fixed

- Cache paths are now collision-free: each of repo, revision and file is
  split into path atoms that are sanitized separately, so subdirectory files
  keep real subdirectories and a flat name like `sub_model.bin` can no longer
  share a cache file with `sub/model.bin`. Previously the flattened cache
  paths collided, the mirror received one pinned file's bytes under the
  other's name, and the manifest recorded both as verified.
- Gitee AI sync recovers from an interrupted first clone: a clone directory
  left behind without `.git` (killed process, OOM, sleep during a long push)
  is cleared and re-cloned instead of failing every later run with
  "destination path already exists". Repo ids that would place the clone
  outside the clone root are refused outright.
- `hflock list` keys status by repo@revision (the same key the `--check`
  gate diffs on). Previously a manifest still holding the old revision's
  entries marked a newly pinned revision verified, and two weights pinning
  different revisions of one repo merged their hash counts and mirrors.

### Changed

- `hflock sync` validates the `gitee-ai` target up front: on a machine
  without git in PATH the run now fails before any download starts instead
  of after the full weight download.

## [0.2.0] - 2026-09-15

### Fixed

- Glob expansion now follows the Hugging Face tree API's `Link rel="next"`
  pagination. Repos spanning multiple pages (default page size 1000) no
  longer silently lose every file past page 1 from the hash manifest.
- A glob pattern that matches zero files now fails the run with an error
  naming the pattern and repo@revision. Previously it exited 0 and wrote an
  empty manifest — the CI gate verified nothing and still passed.

### Added

- `hflock sync` (the plan's m2 milestone): concurrent, resumable downloads
  (Range-based) and mirror upload to ModelScope (their REST API: repo
  ensure, LFS batch, presigned PUT, commit) and Gitee AI (git push, the
  platform's documented upload mechanism). The manifest records each
  entry's mirrors. Tokens come from `HFLOCK_GITEE_TOKEN` /
  `HFLOCK_MODELSCOPE_TOKEN`.
- `hflock init` (m3): generates a weights.lock.yaml pinning a Hugging Face
  repo — the revision is resolved to its commit sha when possible, default
  pins are the repo's metadata files, and `--files` / `--all` override.
- `hflock list` (m3): per-weight status table — pins, hashed files,
  mirrors, verified/unverified.
- `hflock verify --check <baseline.json>` (m3): diffs a freshly computed
  manifest against a trusted baseline and exits 1 on any hash, size,
  missing or extra entry — the CI air-gap gate.
- `hflock --version` and this CHANGELOG.

## [0.1.0] - 2026-08-27

### Added

- Declarative `weights.lock.yaml` (parse + validate) and the SHA256
  verifier: `hflock verify` downloads pinned weights from Hugging Face and
  emits `weights.lock.manifest.json`.

[Unreleased]: https://github.com/SuperMarioYL/hflock/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/SuperMarioYL/hflock/releases/tag/v0.5.0
[0.4.0]: https://github.com/SuperMarioYL/hflock/releases/tag/v0.4.0
[0.3.0]: https://github.com/SuperMarioYL/hflock/releases/tag/v0.3.0
[0.2.0]: https://github.com/SuperMarioYL/hflock/releases/tag/v0.2.0
[0.1.0]: https://github.com/SuperMarioYL/hflock/releases/tag/v0.1.0
