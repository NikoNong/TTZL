# TTZL Desktop 单文件安装包

这是原 NSIS 安装器外面的一层小程序。发布时把 NSIS 和原版 APK 的原始字节附在后面，用户只需下载、运行一个 EXE。

打开后显示“正在准备游戏文件”及进度。两份载荷大小和 SHA 都验证通过后，运行原 NSIS；它看到的目录仍是：

```
临时目录/
  Setup.exe
  游戏包/ttzl/TTZL.apk
```

NSIS 继续负责安装、覆盖更新、APK 的完整复制，以及存档和日志保护。外层只清理自己这一回新建的临时目录。取消解包也会清理。它不运行 cmd.exe、不改原安装器、不修改 APK、不安装第三方模拟器。

## 构建

先按原流程构建 0.2.1 的内层 NSIS 和 `.build.json`。随后运行：

```bash
python /workspace/ttzl-pc/installer-bootstrap/build_bootstrap.py \
  --setup /实际路径/TTZL-Desktop-Setup.exe \
  --setup-receipt /实际路径/TTZL-Desktop-Setup.exe.build.json \
  --apk /dev/shm/ttzl-pc/original/latest-input.apk \
  --version 0.2.1 \
  --output /实际发布目录/TTZL-Desktop-0.2.1-Setup.exe
```

输出必须是新文件。builder 会核对 NSIS 构建回执和原版 APK 的既定 SHA，再编译 Windows x64 GUI 程序。manifest 的 SHA 固定写进这个程序；每个载荷也分别绑定 SHA、大小和相对位置。尾部位置使用 uint64，支持超过 2 GB 和 4 GB 的文件位置，不使用 NSIS 的大型数据块。

源文件在打包过程中再做一次流式 SHA 校验，完成后才发布最终文件名。`.build.json` 记录完整产物、manifest、stub 和原始载荷身份；`.manifest.json` 为调试用的同一清单。

`--stub-only` 只做交叉编译，不附加游戏；这样得到的 `.stub.exe` 不能发布或安装。`validation/` 中的 0.2.0 文件属于这类检查产物，已发布的 0.2.0 安装包没有改动。

## 已验证的范围

Go 单元测试验证了中文和空格路径、拒绝覆盖、取消、超过 4 GB 的读取偏移、截断、路径穿越、重叠和溢出。真实文件测试流式读过 33,115,591 字节 NSIS 与 2,721,091,488 字节原版 APK；实际 manifest 还核对了已编译 stub 中固定的 SHA。篡改 manifest、NSIS 和 APK 的负例均拒绝，不占用第二份多 GB 的测试包。

Windows x64 交叉编译和 PE GUI 子系统检查通过。没有在 Windows 上执行安装器；不能把这里的流式校验说成 Windows 安装实测。完整记录见 `validation/verification.json` 与 `validation/real-stream-tests.log`。

重新测试：

```bash
SFX_TEST_SETUP=/workspace/ttzl-pc/releases/TTZL-Desktop-0.2.0-Setup.exe \
SFX_TEST_APK=/dev/shm/ttzl-pc/original/latest-input.apk \
SFX_TEST_STUB=/workspace/ttzl-pc/installer-bootstrap/validation/TTZL-Desktop-0.2.0-Bootstrap.stub.exe \
SFX_TEST_MANIFEST=/workspace/ttzl-pc/installer-bootstrap/validation/TTZL-Desktop-0.2.0-Bootstrap.stub.exe.manifest.json \
GOCACHE=/dev/shm/ttzl-pc/gocache \
/dev/shm/ttzl-pc/toolchain/go/bin/go test -count=1 -v ./...
```
