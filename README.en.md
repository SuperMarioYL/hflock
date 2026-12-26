[简体中文](./README.md) · [Website](https://hflock.lei6393.com) · [GitHub](https://github.com/SuperMarioYL/hflock)

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/hero-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/hero-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/hero-dark.svg">
  <img src="./assets/presentation/hero-light.svg" width="960" alt="Hero diagram">
</picture>

# hflock

**Mirror model weights from Hugging Face to Gitee AI / ModelScope with a checkable hash manifest.**

hflock reads repositories, revisions and file lists from a YAML lockfile: `hflock init` generates the lockfile and resolves the revision to a commit sha when the Hugging Face API answers; `hflock sync` downloads the files and mirrors them to Gitee AI and ModelScope; `hflock verify` re-downloads every file, computes its SHA256 and byte count, and writes a JSON manifest; `hflock verify --check` diffs that manifest against a baseline you retain as the CI air-gap gate; `hflock list` reports per-pin mirror and hash status.

## Why use it

When a CI or air-gap build pulls DeepSeek/Qwen/GLM weights, relying directly on Hugging Face's network and a mutable upstream branch is fragile; even a successful download leaves no proof that the bytes match the previous build. hflock pins the repository, revision and files in a declarative lockfile, mirrors the files to Gitee AI and ModelScope, and records the SHA256, size and mirrors of the received bytes in a manifest you can keep and compare.

- **Declare the input** — Keep repository, revision and filenames in YAML; `init` resolves the revision to a commit sha when the API is available.
- **Mirror and record** — `sync` downloads concurrently and uploads to Gitee AI / ModelScope; the manifest records each entry's mirrors and hash.
- **CI gate** — `verify --check` diffs against a trusted baseline, exits 1 on any hash, size, missing or extra entry, and refuses to overwrite the baseline with its own output.
- **Reproduce offline** — The bundled fixture and local stand-ins run the full `init → sync → verify → list` flow.

## Architecture

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/architecture-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/architecture-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/architecture-dark.svg">
  <img src="./assets/presentation/architecture-light.svg" width="960" alt="Architecture diagram">
</picture>

The lockfile loader validates the request. The Hugging Face source resolves explicit filenames or globs and streams downloads through a SHA256 hasher into a local cache (cross-run Range resume applies only to immutable full commit-sha pins). The verifier writes repository, revision, path, size and digest to the manifest; `verify --check` diffs a fresh run against a baseline manifest you retain (the CI air-gap gate) and refuses to write its own output over that baseline — `--check` and `--manifest` must name different files. After downloading, `sync` uploads the files to both mirror targets and records those mirrors in the manifest.

| Component | Responsibility |
| --- | --- |
| `YAML lockfile` | internal/lockfile |
| `HF source` | internal/mirror/hf.go |
| `Download + SHA256` | internal/verify/verify.go |
| `Mirror targets` | internal/mirror/gitee.go, internal/mirror/modelscope.go |
| `Sync runner` | internal/sync/sync.go |
| `JSON manifest` | Hash entries, sizes and mirrors |

## Install and quickstart

Build with the version declared in the repository manifest. Run the example from the repository root.

```bash
git clone https://github.com/SuperMarioYL/hflock.git
cd hflock
go build -o hflock ./cmd/hflock
bash examples/demo.sh
```

`examples/demo.sh` starts local stand-ins for the Hugging Face fixture API, a ModelScope REST mock and bare git repositories for Gitee AI on loopback, then runs `init`, `sync`, `verify --check` and `list` with the built binary on three small metadata files. No network, tokens or production weights are involved. To run the verify-only example, `python3 examples/presentation-demo.py` hashes nine small files across the three example repositories.

## Recorded demo

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/process-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/process-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/process-dark.svg">
  <img src="./assets/presentation/process-light.svg" width="960" alt="Process diagram">
</picture>

Three revision-pinned metadata files are mirrored to local Gitee AI / ModelScope stand-ins, re-hashed and checked against the baseline manifest.

```text
$ go build -o hflock ./cmd/hflock

$ ./hflock init deepseek-ai/DeepSeek-V3 --revision v3.0
pinned deepseek-ai/DeepSeek-V3@801fbdff1a360d2ee357a688bbb92d461e3c50a3 (3 file pattern(s)) -> weights.lock.yaml

$ ./hflock sync weights.lock.yaml --gitee-base "$HFLOCK_GITEE_BASE" --modelscope-base "$HFLOCK_MODELSCOPE_BASE"
synced 3 file(s) from 1 weight(s) to gitee-ai+modelscope; manifest -> weights.lock.manifest.json

$ ./hflock verify weights.lock.yaml --manifest verify.manifest.json --check weights.lock.manifest.json
verified 3 file(s) from 1 weight(s); manifest -> verify.manifest.json
check passed: 3 entries match weights.lock.manifest.json

$ ./hflock list weights.lock.yaml
REPO                     REVISION                                  PINS  HASHED  MIRRORS                                                              STATUS
deepseek-ai/DeepSeek-V3  801fbdff1a360d2ee357a688bbb92d461e3c50a3  3     3       gitee-ai:deepseek-ai/DeepSeek-V3,modelscope:deepseek-ai/DeepSeek-V3  verified
```

`examples/demo_env.py` writes the stand-in addresses and tokens to a temporary `env.sh`, which `examples/demo.sh` and `docs/demo.tape` source first; the stand-ins only listen on loopback. The complete command and output are recorded in [docs/demo-results.json](./docs/demo-results.json), and the inputs and reproduction code are included in the repository.

![Recorded demo: init → sync → verify --check → list](./assets/demo.gif)

The GIF is rendered from [docs/demo.tape](./docs/demo.tape) with `vhs` and runs the same offline flow as `examples/demo.sh`.

## Usage

The CLI exposes the following operations. Commands after the example use your own paths or identifiers.

```bash
# Generate a lockfile pinning an HF repo (metadata files by default;
# --files for explicit patterns, --all for every file)
hflock init deepseek-ai/DeepSeek-V3 --revision v3.0

# Download + hash + mirror upload (Gitee AI + ModelScope; tokens via env or flags)
HFLOCK_GITEE_TOKEN=… HFLOCK_MODELSCOPE_TOKEN=… hflock sync weights.lock.yaml

# Re-download and hash, diffing against a trusted baseline manifest
# (the CI air-gap gate: any difference exits 1; --check and --manifest must
# name different files, so the fresh output never overwrites the baseline)
hflock verify weights.lock.yaml --manifest build/manifest.json --check weights.lock.manifest.json

# Show per-weight mirror and hash status
hflock list weights.lock.yaml
```

Bundled fixture offline verify example (no real network):

```bash
python3 examples/presentation-demo.py
```

## Configuration

`--hf-base` or `HFLOCK_HF_BASE` selects the HTTP source. `--workdir` or `HFLOCK_WORKDIR` selects the download cache. `--manifest/-m` selects the output file (it must differ from `--check`); `--progress` enables per-file progress. `sync` additionally supports `--mirrors` (upload targets, default gitee-ai,modelscope), `--concurrency` (parallel downloads), `--gitee-base` / `--modelscope-base` (mirror base overrides), `HFLOCK_GITEE_TOKEN` / `HFLOCK_MODELSCOPE_TOKEN` upload tokens, and `HFLOCK_GITEE_USER` (git https username, default oauth2). The demo uses a temporary `HFLOCK_WORKDIR` to isolate its cache.

## Integrations and responsibilities

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/integrations-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/integrations-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/integrations-dark.svg">
  <img src="./assets/presentation/integrations-light.svg" width="960" alt="Integrations diagram">
</picture>

The following routes are implemented in the source. Choose the input that matches your task and keep the resulting artifact with your project.

| Route | Implemented role |
| --- | --- |
| YAML | Repository/revision/file selection |
| Hugging Face HTTP | Download source (Range resume for immutable commit pins) |
| ModelScope REST | Mirror upload (repo ensure / LFS batch / presigned PUT / commit) |
| Gitee AI git push | Mirror upload (the platform's documented git flow) |
| Loopback fixture | Offline reproduction |
| JSON manifest | SHA256, byte counts and mirrors |

## Limits and next steps

- The demo drives local stand-ins with three small metadata fixtures, not production weights or real mirror uploads; real mirror uploads need platform tokens.
- Mirror upload ships in sync: ModelScope via its REST API (repo ensure, LFS batch, presigned PUT, commit); Gitee AI has no REST upload API, so hflock drives the git push flow from its official docs — large LFS pushes there require the operator's own gai / git-lfs setup.
- Every run re-processes the full pin set (no delta sync). Cross-run resume applies only to immutable full commit-sha pins; mutable revisions such as branches and tags are fetched fresh each run. A file covered by more than one pin is downloaded once and recorded once. Gitee AI and ModelScope mirror one revision per repo, so sync rejects a lockfile that pins one repo at multiple revisions before downloading or uploading anything (verify still processes such a lockfile).
- init expands and validates the pin set at the revision it writes: a glob that matches no files fails at init instead of leaving a lockfile that only fails in the next verify/sync run.
- A newly computed digest records received bytes; it does not establish upstream authenticity — --check only diffs against a baseline manifest you retain. When --check and --manifest name the same file the run is refused, so the fresh output can never overwrite the baseline. Use immutable revisions when reproducibility matters.

More mirror platforms, delta sync, and signed (PGP/sigstore) provenance are future work.

## License and contributions

See [LICENSE](./LICENSE). Version history is in [CHANGELOG](./CHANGELOG.md). When reporting an issue, include a minimal input, the command, and the observed output.
