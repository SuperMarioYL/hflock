# hflock demo tape (vhs). Renders the full offline happy path to assets/demo.gif:
# build -> local stand-ins (HF fixture API, ModelScope mock, Gitee bare repos)
# -> init -> sync -> verify --check -> list. Mirrors examples/demo.sh.
# Fully offline; re-render with `vhs docs/demo.tape`.
Output assets/demo.gif

Set FontSize 14
Set Width 1720
Set Height 460
Set Padding 24
Set Theme "Dracula"
Set TypingSpeed 8ms

Type "echo 'hflock: pin CN model weights, mirror to Gitee AI + ModelScope, verify hashes'"
Enter
Sleep 1s

Type "go build -o hflock ./cmd/hflock"
Enter
Sleep 2s

Type "python3 examples/demo_env.py --state-dir /tmp/hflock-demo &"
Enter
Sleep 1200ms

Type "source /tmp/hflock-demo/env.sh && cp hflock /tmp/hflock-demo/ && cd /tmp/hflock-demo"
Enter
Sleep 1s

Type "./hflock init deepseek-ai/DeepSeek-V3 --revision v3.0"
Enter
Sleep 2500ms

Type "./hflock sync weights.lock.yaml --gitee-base $HFLOCK_GITEE_BASE --modelscope-base $HFLOCK_MODELSCOPE_BASE"
Enter
Sleep 4s

Type "./hflock verify weights.lock.yaml --manifest verify.manifest.json --check weights.lock.manifest.json"
Enter
Sleep 3s

Type "./hflock list weights.lock.yaml"
Enter
Sleep 4s

Type "cd - >/dev/null; rm -f hflock; kill $(cat /tmp/hflock-demo/server.pid) 2>/dev/null"
Enter
Sleep 1s
