[English](./README.en.md) · [Website](https://hflock.lei6393.com) · [GitHub](https://github.com/SuperMarioYL/hflock)

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/hero-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/hero-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/hero-dark.svg">
  <img src="./assets/presentation/hero-light.svg" width="960" alt="Hero diagram">
</picture>

# hflock

**把模型权重从 Hugging Face 镜像到 Gitee AI / ModelScope，并留下可校验的哈希清单。**

hflock 读取 YAML 锁文件中的仓库、revision 和文件列表：`hflock init` 生成锁文件，并在 Hugging Face API 可用时把 revision 解析为 commit sha；`hflock sync` 下载文件并镜像到 Gitee AI 与 ModelScope；`hflock verify` 重新下载并计算每个文件的 SHA256 与字节数，输出 JSON 清单；`hflock verify --check` 把新清单与你自己保存的基线清单逐条比对，作为 CI 气隙门禁；`hflock list` 汇总每个 pin 的镜像与哈希状态。

## 为什么需要它

在 CI 或气隙构建里拉取 DeepSeek/Qwen/GLM 权重时，直接依赖 Hugging Face 的网络和上游分支都不稳定；即使下载成功，也很难证明这次构建拿到的字节和上次一致。hflock 把仓库、revision 和文件固定在声明式锁文件里，把文件镜像到 Gitee AI 与 ModelScope，并把实际下载字节的 SHA256、大小和镜像记录进可保存、可比较的清单。

- **声明输入** — 仓库、revision 和文件名保存在 YAML 中；`init` 会在 API 可用时把 revision 解析为 commit sha。
- **镜像与记录** — `sync` 并发下载并上传到 Gitee AI / ModelScope，清单记录每个条目的 mirror 与哈希。
- **CI 门禁** — `verify --check` 与可信基线逐条比对，任何哈希、大小、缺失或多余条目都退出 1，且拒绝把本次输出覆盖到基线上。
- **离线复现** — 随仓 fixture 与本地 stand-in 可运行完整的 `init → sync → verify → list` 流程。

## 架构

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/architecture-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/architecture-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/architecture-dark.svg">
  <img src="./assets/presentation/architecture-light.svg" width="960" alt="Architecture diagram">
</picture>

锁文件加载器校验请求；Hugging Face 源解析文件名或 glob，将下载流同时写入本地缓存并计算 SHA256（跨运行 Range 续传仅适用于不可变的完整 commit SHA pin）。验证器把仓库、版本、路径、大小和摘要写入清单；`verify --check` 把新一次运行与你自己保存的基线清单逐条比对，作为 CI 气隙门禁，并拒绝把基线写成本次输出（`--check` 与 `--manifest` 必须是不同文件）。`sync` 下载后把文件上传到两个镜像目标，并在清单中记录 mirrors。

| 组件 | 职责 |
| --- | --- |
| `YAML lockfile` | internal/lockfile |
| `HF source` | internal/mirror/hf.go |
| `Download + SHA256` | internal/verify/verify.go |
| `Mirror targets` | internal/mirror/gitee.go, internal/mirror/modelscope.go |
| `Sync runner` | internal/sync/sync.go |
| `JSON manifest` | Hash entries, sizes and mirrors |

## 安装与快速上手

使用仓库清单指定的运行时版本构建，并在仓库根目录运行示例。

```bash
git clone https://github.com/SuperMarioYL/hflock.git
cd hflock
go build -o hflock ./cmd/hflock
bash examples/demo.sh
```

`examples/demo.sh` 在 loopback 上启动 Hugging Face fixture API、ModelScope REST mock 和 Gitee AI 裸 git 仓库 stand-in，再用刚构建的二进制对三个小型元数据文件依次运行 `init`、`sync`、`verify --check` 和 `list`。全程不访问网络、不需要令牌，也不是生产权重。只想运行验证步骤时，可运行 `python3 examples/presentation-demo.py` 获取三个示例仓库九个小文件的哈希输出。

## 实际运行示例

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/process-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/process-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/process-dark.svg">
  <img src="./assets/presentation/process-light.svg" width="960" alt="Process diagram">
</picture>

三个按 revision 固定的元数据文件被镜像到本地 Gitee AI / ModelScope stand-in，重新哈希并与基线清单比对。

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

本地 stand-in 的地址与令牌由 `examples/demo_env.py` 写入临时 `env.sh`，`examples/demo.sh` 与 `docs/demo.tape` 都会先 source 该文件；它们只监听 loopback。完整命令与输出保存在 [docs/demo-results.json](./docs/demo-results.json)，输入和复现代码均随仓提供。

![录制演示：init → sync → verify --check → list](./assets/demo.gif)

GIF 由 [docs/demo.tape](./docs/demo.tape) 通过 `vhs` 渲染，执行与 `examples/demo.sh` 相同的离线流程。

## 用法

CLI 提供以下操作。示例之外的命令需要替换成你的仓库、文件路径或标识。

```bash
# 生成锁文件：pin 一个 HF 仓库（默认 pin 元数据文件；--files 指定模式，--all 全部文件）
hflock init deepseek-ai/DeepSeek-V3 --revision v3.0

# 下载 + 哈希 + 镜像上传（Gitee AI + ModelScope；令牌经环境变量或 flag）
HFLOCK_GITEE_TOKEN=… HFLOCK_MODELSCOPE_TOKEN=… hflock sync weights.lock.yaml

# 重新下载并哈希，与可信基线清单比对（CI 气隙门禁：任何差异退出码 1；
# --check 与 --manifest 必须是不同文件，本次输出不会覆盖基线）
hflock verify weights.lock.yaml --manifest build/manifest.json --check weights.lock.manifest.json

# 查看每个 pin 的镜像与哈希状态
hflock list weights.lock.yaml
```

随仓 fixture 的离线验证示例（不访问真实网络）：

```bash
python3 examples/presentation-demo.py
```

## 配置

`--hf-base` 或 `HFLOCK_HF_BASE` 指定 HTTP 源；`--workdir` 或 `HFLOCK_WORKDIR` 指定下载缓存；`--manifest/-m` 指定输出文件（必须与 `--check` 不同）；`--progress` 显示进度。`sync` 额外支持：`--mirrors` 选择上传目标（默认 gitee-ai,modelscope）、`--concurrency` 并行下载数、`--gitee-base` / `--modelscope-base` 覆盖镜像地址、`HFLOCK_GITEE_TOKEN` / `HFLOCK_MODELSCOPE_TOKEN` 上传令牌、`HFLOCK_GITEE_USER` 指定 git https 用户名（默认 oauth2）。示例使用临时 `HFLOCK_WORKDIR` 隔离缓存。

## 集成与职责分工

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="./assets/presentation/integrations-mobile-dark.svg">
  <source media="(max-width: 600px)" srcset="./assets/presentation/integrations-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./assets/presentation/integrations-dark.svg">
  <img src="./assets/presentation/integrations-light.svg" width="960" alt="Integrations diagram">
</picture>

以下路径已有源码实现。按任务选择输入，并把生成的结果与项目一起保存。

| 路径 | 已实现职责 |
| --- | --- |
| YAML | Repository/revision/file selection |
| Hugging Face HTTP | Download source (Range 续传，仅不可变 commit) |
| ModelScope REST | Mirror upload（建仓 / LFS batch / 预签名 PUT / commit） |
| Gitee AI git push | Mirror upload（平台文档的 git 流程） |
| Loopback fixture | Offline reproduction |
| JSON manifest | SHA256, byte counts and mirrors |

## 限制与后续方向

- 示例用三个小型元数据 fixture 驱动本地 stand-in，不是生产权重或真实镜像上传；真实镜像上传需要各平台令牌。
- sync 已实现镜像上传：ModelScope 走其 REST API（建仓、LFS batch、预签名 PUT、commit）；Gitee AI 无 REST 上传接口，按其官方文档走 git push 流程——Gitee AI 上的大文件 LFS 推送需要操作者自行配置 gai / git-lfs。
- 每次运行重新处理整个 pin 集，不做增量/差量同步；跨运行的断点续传只对不可变的完整 commit SHA 生效，分支、标签等可变 revision 每次运行都完整重新下载。同一个 repo@revision 下的同一文件被多个 pin 覆盖时只下载一次、清单里也只记一条。Gitee AI 和 ModelScope 每个仓库只保存一个 revision，sync 遇到同一 repo 钉住多个 revision 的锁文件会在下载/上传前直接报错（verify 仍可处理）。
- init 会按它写入的 revision 展开并校验 pin 集：glob 没有匹配任何文件时在 init 阶段就失败，而不是留下一个等到 verify/sync 才报错的锁文件。
- 新计算的摘要记录收到的字节，不证明上游真实性；--check 只与你自己保留的基线清单比对。--check 与 --manifest 指向同一文件时会被拒绝——本次输出绝不会覆盖基线。需要复现时应使用不可变版本。

镜像更多平台、差量同步、签名（PGP/sigstore）溯源是后续工作。

## 许可与贡献

许可见 [LICENSE](./LICENSE). 版本历史见 [CHANGELOG](./CHANGELOG.md). 反馈问题时请提供最小输入、执行命令和实际输出。
