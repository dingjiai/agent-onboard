#!/usr/bin/env bash
# Finder double-click launcher for agent-onboard macOS bench suite.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd -P)"
cd "$REPO_ROOT"

echo "============================================================"
echo " agent-onboard macOS 全量压测套件（零宿主污染隔离沙箱）"
echo "============================================================"
echo "  [1] 快速冒烟压测 (smoke, 约 3-5 分钟)"
echo "  [2] 全量压测 (full, 含多轮镜像隔离与长稳循环)"
echo "  [3] 全量压测 + 真实 OpenAI CDN Codex App 下载验签 (full --live-codex-app)"
printf "请选择 [1/2/3，回车默认 2]: "
read -r choice || true

ARGS=(--profile full)
case "${choice:-2}" in
  1) ARGS=(--profile smoke) ;;
  3) ARGS=(--profile full --live-codex-app) ;;
  *) ARGS=(--profile full) ;;
esac

echo
bash "$SCRIPT_DIR/run-bench-macos.sh" "${ARGS[@]}"
rc=$?
echo
echo "压测退出码: $rc"
printf "压测完成，按回车关闭窗口..."
read -r _ || true
exit "$rc"
