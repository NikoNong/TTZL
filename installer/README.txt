TTZL Desktop 自带运行环境安装包构建

电脑版目前仍有黑屏问题，暂时不能正常游玩；已确认可以正常关闭。本次作为开发交接包提供，尚未通过完整游戏验证。

本目录负责 Windows 10/11 x64 当前用户安装器，使用 NSIS amd64-unicode 目标。安装与卸载继续显式使用原有 SetRegView 64，产品登记键与数据目录不变。主程序和 Lunaria runtime 都冻结后，再构建正式 Setup.exe；不在此下载工具、APK或运行环境，不发布构建产物。

构建命令：
  bash /workspace/ttzl-pc/installer/build.sh \
    --runtime-dir /明确指定的冻结runtime目录 \
    /workspace/ttzl-pc/TTZL-Desktop.exe \
    /workspace/ttzl-pc/TTZL-Desktop-Setup.exe \
    /workspace/ttzl-pc/installer/installer-readme.txt \
    0.2.1

--runtime-dir 必填。后四个位置参数依次为主程序、输出安装包、安装说明和三段版本号；可省略使用 build.sh 默认值。运行环境目录应直接包含 lunaria.exe、14个配套DLL（含sqlite3.dll）、runtime/、syslib-arm64/和licenses/，不能传项目根目录或带用户数据的运行目录。Windows版的JVM/Android shim已编入EXE，runtime/目录可以为空；不能因此漏掉配套DLL或syslib。这里只做静态PE/x64和文件检查，不运行游戏。

构建器会：
  * 校验 lunaria.exe、基础DLL依赖及4个guest syslib存在，licenses非空。
  * 收录 runtime-dir 中全部普通文件，生成逐文件安装/卸载指令与SHA256清单，不用递归通配符。
  * 拒绝符号链接、Windows非法/保留路径、大小写冲突、APK、私钥文件及data/profiles/cache/logs等用户数据目录。
  * 限制runtime单文件128MiB、总量512MiB；主EXE和说明单文件64MiB。大型APK必须作为sidecar保留。
  * 在临时目录编译，重新校验输入未变化并检查安装器后才写正式输出；生成 Setup.exe.build.json。

已有NSIS 3.x可通过MAKENSIS和NSISDIR指定；当前环境使用/dev/shm/ttzl-pc/nsis/usr/bin/makensis。build.sh不会自动下载工具。prepare-nsis.sh是单独的显式工具准备步骤，工具来源见toolchain-provenance.json；本次验证未执行下载。

安装到 %LOCALAPPDATA%\Programs\TTZL Desktop；runtime-dir内容逐项安装到该目录的runtime\，清单安装到runtime-files.json。完整ZIP中Setup.exe与“游戏包”同级；安装阶段仅枚举游戏包\ttzl和游戏包\crownless两个目录中的*.apk与*.apks，按实际扩展名复核并跳过目录，将它们复制到 $INSTDIR\游戏包 对应子目录。开始菜单与桌面快捷方式始终传 --game-dir "$INSTDIR\游戏包"，不再沿用旧解压目录注册表路径。成功复制后用户可删除原解压文件夹。无sidecar或跳过复制时仍可单独安装，之后导入现有APK或完整APKS。

APK/APKS不进入NSIS数据块，避免安装器2GB数据块限制。安装时使用宽字符Windows CopyFileW接口复制到目标目录内新建的临时文件，成功后用MoveFileExW（写透提交，不替换已有文件）提交；不使用32位文件长度/手动分块运算。复制失败可重试/取消，原有目标APK保持不变；提交失败可仅重试提交。取消时只尝试删除本次新建的临时文件。仅复制APK/APKS，不递归复制源目录中的存档或其它文件。

覆盖安装不清空runtime目录。卸载逐项删除运行环境清单中的自有文件，遇到被占用文件提示关闭游戏后重试，目录仅非递归删除。特别保留 $INSTDIR\游戏包\ttzl 与 crownless（用户可能覆盖更新APK）、%APPDATA%\TTZLDesktop 的配置、游戏存档和诊断日志；不删除源sidecar。不要把用户数据或APK放进runtime-dir后再构建。

验证命令：
  python3 /workspace/ttzl-pc/installer/test_installer.py

测试使用临时tiny synthetic runtime和launcher夹具，编译得到的小安装包仅用于验证打包清单，不能运行游戏，也不应发布。它覆盖全部文件纳入、逐文件卸载、路径转义、缺文件/符号链接/APK/数据目录拒绝、sidecar不被内嵌，以及安装时APK/APKS复制/失败分支/固定目标/卸载保留的静态约束。旧的TTZL-Desktop-Setup.validation.exe是此前“仅启动器”脚本的历史产物，不属于当前自带运行环境方案。

验证边界：NSIS编译、PE/asInvoker清单、静态卸载范围与输入散列；没有Windows实机安装/升级/卸载、真实大文件复制、快捷方式、图形/声音、游戏兼容性或存档持久性验收。正式交付前由主流程使用冻结的真实runtime重建，并如实保留这些边界。
