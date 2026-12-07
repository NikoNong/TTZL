# TTZL Desktop

Windows 桌面端 TTZL 启动器、NSIS 安装器与内置 Lunaria ARM64 运行环境工程仓库。

- **永久下载发布站**：https://nikonong.github.io/TTZL/
- **GitHub Releases**：https://github.com/NikoNong/TTZL/releases

## 仓库结构

- `docs/` — 极简黑金单栏 GitHub Pages 发布下载页（由 `docs/releases.json` 驱动）
- `launcher/` — Windows Go 桌面启动器、本地存档管理与诊断采集模块
- `installer/` — NSIS 安装脚本、文件清单生成（`runtime_manifest.py`）与静态检查（`verify-installer.py`）
- `installer-bootstrap/` — 大文件自解压外层引导源码
- `patches/` — Windows 文件名/TLS 根证书/磁盘统计修复补丁与 5 项模拟器性能优化补丁
- `tools/publish_release.py` — 自动化校验清单、Release 上传（严格遵守 2 GiB 上限，不私自分卷，支持 `--external-asset` 回填外链）与 Pages 部署脚本
- `evidence/` — 构建记录与历史校验 JSON/文档

> 本仓库仅追踪源码、补丁与发布页元数据；大型编译产物（`.exe`/`.dll`/`.so`）、源码打包文件及原版游戏 APK 不纳入 Git 版本控制，均通过 GitHub Releases 或外链镜像分发。
