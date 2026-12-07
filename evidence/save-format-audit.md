存档协议只读审计，2026-12-03

已审计手机版现行 2.9.21 源码、用户提供的三份 ZIP、原版 2.9.3 与 2.9.6 APK 中经过认证的关卡和章节表，以及两份 Lunaria 实际生成的原版存档。没有修改游戏、用户 ZIP 或运行时存档。完整文件 SHA256、表内容、目录差异和结构化规则见同目录 `save-format-audit.json`。

本报告确认文件协议和静态转换规则，不代表 Windows 或 Android 真机游玩验收。实际源码类的十项离线交叉检查全部通过，具体结果在 JSON 的 `sourceJavaFixtureCrosscheck`。

**手机交互必须保留的规则**

导入入口的两项为 `Crownless` 和 `导回原版（只同步进度）`，见 `MainActivity.chooseGame`。回导原版先选源 ZIP，再独立选择原版刚导出的完整 ZIP 作为底档；只提供 UUID 不足以转换，`SaveZip96.retargetOriginal` 明确拒绝这种方式。随后显示转换预览，另存 `ew6_savegame_Purgatory.zip`，禁止覆盖任一输入。手机工具不直接写原版私有存档，用户在原版游戏内导入输出 ZIP。无可同步变化时，转换器返回底档 ZIP 原字节，不生成有变化的结果。

原版人物、装备、金币、勋章、养成和已有领奖记录全部沿用独立底档。若选择底档后又玩过原版，必须重新导出再转换，不能拿过时底档覆盖后来的进度。

**实际三份用户 ZIP**

|文件|ZIP 字节|成员|HQ 格式|进度|回导原版|
|---|---:|---:|---|---|---|
|ew6_savegame.zip|3,092|5|原版，117|69 个 0 星记录|可作为完整原版底档；UUID 有效且匹配 HQ|
|Purgatory-Crownless-Starter-Save-2.9.16.zip|2,772|3|CWS1，117|69 个 0 星记录|没有已通关项目可新增；与此原版底档转换后字节完全不变|
|Purgatory-Crownless-Full-Unlock-Save-2.9.13.zip|49,803|13|CWS1，117|548 个 3 星记录|明确拒绝，包含全解锁测试档标记|

三份的主存档与备份均逐字节相同，长度和 MD5 全部有效。用户当前 `ew6_savegame.zip` 是 3,092 字节的完整导出，不是历史记录中提过的另一个空存档。

全解锁标记为文件 `crownless_test_profile150.cfg`，内容必须是 ASCII `CROWNLESS_PERSONAL_TEST_PROFILE_V1\n`，共 35 字节。普通 Crownless 导入检查标记内容；回导原版只要出现该文件名便拒绝。此规则是兼容限制，不是能抵抗恶意编辑者删除标记的防作弊签名。

**格式、内容识别与边界**

通过文件内容识别，不能依赖扩展名、ZIP 名称、包名或 `update.json`。ZIP 以 `50 4b 03 04` 开头；HQ 的 LE32 魔数为原版 `0x45415359`（磁盘字节 `59 53 41 45`）或 Crownless `0x31535743`（`CWS1`）。HQ 的 28 字节头结构：魔数 4 字节、版本 LE32、正文长度 LE32、16 字节 MD5，后接 protobuf。普通检查允许头版本 1、115、117；回导底档要求 117。

MD5 输入为 `正文 || ASCII域`，原版域 `ew6android`，Crownless 域 `crownless1`。长度必须等于文件字节数减 28。此 MD5 是格式与损坏检查，不是真实性证明。正文根字段 1 是人物/物品/资源等 Corps，字段 2 是 Progress，字段 3 是设备标识。

`uuid.sav` 最大 4,096 字节：28 字节头内 offset 0 为版本 1，offset 4、8 为两个字符串长度，长度之和必须等于正文；MD5 为 `正文 || androiduuid`。第一个 UTF-8 字符串是设备标识，原版底档须与主 HQ 字段 3 匹配。审计输出没有记录设备标识原文。

ZIP 最多 256 个成员，单成员展开最多 32 MiB，总展开最多 128 MiB。拒绝目录、重复、路径穿越、不允许的子目录和 CRC 错误。`SaveZip96` 允许安全根文件名 `[A-Za-z0-9_.-]{1,64}`，不能以点开头，且拒绝 `cw-difficulty2918.tmp`。只有下面两个路径允许包含斜杠：

- `files/ew6_buff_state_v1.dat`
- `files/ew6_buff_state_v1.dat.tmp`

手机普通导出没有必需的 release manifest 或外置 SHA 清单。`update.json`、`newindex.json` 是更新数据，不能可靠区分存档的游戏版本。ZIP 注释也不构成身份或兼容性证明。

**实际写入白名单与 Crownless 导入**

`SaveBridge94.allowedName` 的根目录白名单是上述安全名加后缀 `.sav`、`.bak`、`.cfg`、`.dat`，另加三个精确文件名 `crownless_skillpos99.bin`、`ch_battle.bin`、`ew6_active_cd_v2.bin` 和两个嵌套状态文件。旧清档命令 `crownless_test_reset149.cfg` 永远不能应用。ZIP 中安全名称的 `.json` 或 `.txt` 不等于可写入游戏的存档成员。

普通导入跳过 `uuid.sav`、`update.json`、`newindex.json`、`cw-difficulty2918.dat`。保留目标设备的 UUID 和本地难度。当源 HQ 的非空设备标识与本地不同，重写 HQ 和有效 HQ 备份的字段 3，并重算长度与校验；若本地没有有效 UUID，则要求先启动目标游戏到主界面并退出。不能直接写入别人的 UUID。

输入必须含有效 HQ。损坏的输入 `.bak` 用主 HQ 代替；如果目标已有 `.bak` 而输入没带，也补一份主 HQ。随后 `SaveFormat150.sealProfiles` 将有效的 `headquarter.sav`、`headquarter.bak`、`other.sav` 封装为 CWS1。这是单向导入封装，回导原版不能通过简单反改魔数完成。

完整 ZIP 导入是个人档案替换：以下已知侧文件若在输入中缺席，须在备份后事务删除，避免上一份人物养成或领取信息残留：

`skin_stats.sav`、`museum_stats.sav`、`general_stars.sav`、`commander_ability.sav`、`senate_biography.sav`、`senate_arena.sav`、`senate_mail.sav`、`senate_missions.sav`、`rogue_journey.sav`、`skin_luck.sav`、`skin_luck_hq.sav`、`crownless_skillpos99.bin`。

两个嵌套状态文件同样按完整 ZIP 缺席删除。单独 HQ 导入保留缺席侧文件；测试档标记缺席时，两种导入都移除目标原有标记。不能把这条规则扩展成删除所有未知文件、设置或战局。

`cw-difficulty2918.dat` 是 20 字节：LE32 魔数 `0x44323918`、schema 1、mode 0..3、reserved 0、前 16 字节 CRC32。普通导入保持本地值；导出/备份检查并收入；完整备份恢复可恢复它。它与游戏内世界难度记录 92041 不同。

手机桥接导入对不支持的安全根文件名执行跳过，`SaveZip96` 编解码器的名称规则更严格。PC 可统一采用严格验证；不得把所有普通 ZIP 成员直接解压到资料目录。

**回导算法和领奖规则**

入口是 `OriginalProgress150.convert`。原版底档不能有任何 `crownless_` 前缀成员；HQ/可选备份必须是原版魔数和版本 117，不能含根字段 1 → General 字段 12 → 扩展字段 5350020；有效 UUID 须匹配主 HQ。protobuf 解析拒绝关键重复字段、重复关卡 ID、异常 wire、越界长度和无效星数，单消息最多 100,000 字段。

仅迁入兼容目录中的已通关关卡（星数大于 0），取原有与来源星数的最大值，允许该目标版本表中规定的后继关卡零星开放和已审计章节开放。不能复制来源的零星解锁清单、章节清单、二创关卡、征服战局、人物物品、领奖/购买/成就账本或其它侧文件。

原版根级除 Progress 外全部 raw 字节保留；Progress 内除关卡/章节外全部 raw 字节保留；辅助文件沿用底档原字节。输出 HQ 与 `.bak` 相同。领奖账本不清空，重复合并幂等；但旧底档本身无法证明之后没有领奖，因此必须提醒每次重新导出原版底档。

旧 Java 实现对底档中不在其固定表内的关卡直接拒绝；已提升星数的关卡会重建为 ID/星数两个字段。为落实这次“保留未知原版进度”的要求，PC 应明确做两项增强：未知底档记录原样保留但绝不从未知源新增；已有记录提升星数时只改星数字段，保留该记录的未知字段。这两项是有意增强，不能描述成旧手机版逐字复刻。

**当前原版 2.9.6 的实际目录**

不能照搬旧手机版 `OriginalCatalog150`。本次使用项目现存 `inspect_source92.Original` 只读解码两份 APK 的 `assets/json/StageSettings.json`、`CampaignSettings.json`，校验了 EW6GRD1 包头、路径绑定、Ed25519 签名、XChaCha20-Poly1305 认证和正文长度。旧 APK 表与 r150 固定参考表语义完全一致。

|目标|关卡行|唯一 ID|有冲突定义的 ID|可生成目标规则|本次旧 Crownless 可迁入来源|
|---|---:|---:|---|---:|---:|
|原版 2.9.3 / code 184|526|524|506|523|523|
|原版 2.9.6 / code 189|527|525|506|524|519|

43 个关卡的 `UnlockCampaign` 改变，10815 的 `FollowId` 从空变为 20801，章节 34 增加 20116。生成目录共有 44 行规则变化。因此必须使用目标 2.9.6 的新规则，不能仅更换版本名称。

新关 17708 不存在于旧 Crownless 来源；90001 从阿尔苏夫战役变为三王会战，90006 从巴内特战役变为托罗会战，90008 从马奇菲尔德战役变为格伦瓦尔德战役，三者阵营均改变；90002 的 Camp 次序也改变。保守做法是跳过这四个来源 ID 的新增/提升，并原样保留原版底档已有进度。506 的重复定义有冲突，两版均不作为迁入源。

本次可复用的 519 行规则在 JSON 的 `catalogs.original_2_9_6.return_from_crownless_rows`，每行为 `[stageID, 后继ID数组, 开放章节ID数组]`。`rows` 是完整 524 行原版自身规则，不能误当作旧 Crownless 的全部安全输入。

旧二创 24 个扩展关卡 ID 与这两版原版均无交集，生成器只是复制原版 donor 模板到新的扩展 ID，未替换 donor 原 ID。重复但内容完全相同的 30012 可以保留；冲突的 506 不可。`json_e` 资源在两版中经过认证后的正文 SHA 相同，但它是旧二进制表，本次没有冒充 JSON 解码。

存档头版本 117、ZIP 名称、包名都不能区分 2.9.3 与 2.9.6。PC 目录选择必须绑定已验证目标 APK/资源元数据；未来未知作者版本需要再生成和审计目录。这里证明的是所查资源目录语义与协议兼容，未证明每个关卡的全部实际战斗内容相同。

**导入前备份、恢复与 PC 路径**

手机实现先完整停游戏，恢复未完成事务，然后对允许的存档集合建立 SHA256 快照。写临时备份 ZIP、fsync、重开校验 CRC/SHA256，并再次确认活动存档未变化后，原子发布备份，再修改存档。

普通备份包含 `crownless_backup94.txt`，首行 `Crownless 存档备份`；`created=<文件名>` 记录导入新建、备份前不存在的文件，恢复时应删除。普通 manifest 本身不存每文件 SHA，校验依据是备份过程中的快照；迁移前专用备份另有 SHA 记录，二者不要混淆，也不是普通手机导出必需的版本 manifest。

`SaveTransfer119` 在同一文件系统使用 `.crownless-save-preparing`、`.crownless-save-active`、`.crownless-save-finished` 三阶段目录，发布 active 先于任何存档替换。日志记录旧文件存在性和 SHA；失败恢复要验证前镜像再回滚，并移除新建文件。拒绝符号链接和非普通文件。

“恢复导入前存档”选最新未消费的“导入前”备份，不选“恢复前”或“格式升级前”。恢复前再备份当前状态，恢复成功才标记已消费。PC 的备份所有权与索引必须按 package/profile 隔离。

Lunaria 主存档位于 `<data-root>/profiles/<package>/<profile>/`。实际检查的两份 profile 都有有效的原版 117 HQ，且与本地 UUID 匹配。手机 ZIP 中的 `files/` 两个 Lua 状态文件映射到 `Context.getFilesDir()`；PC 必须明确映射到对应 profile 内的 files 根，并与 runtime 路径保持一致。`<data-root>/data/<package>/external` 的 CG 和资源绝不能混入存档包。

手机 `EntryActivity104` 启动前调用 `MigrationBackup104.prepare` 和 `SaveFormat150.prepare`。直接原生运行绕过 Activity 后，PC 不能假设这些 Java 备份/封装步骤自动执行，需在自己的导入/升级链中落实。

主要源码根：`/workspace/crownless/Purgatory-Crownless-Source-2.9.16/project`。适用约束来自该根的 `AGENTS.md`，其现行开头明确正式版 2.9.21，历史段落不覆盖现行发布事实。详细源文件绝对路径与 SHA 在 JSON 的 `sourceFiles`。


**实际手动槽位补充（PC 必须补齐）**

正式关卡保存实测生成 `mcs101.sav`（13,123 字节）及 `mcs101.meta`（32 字节）。手机旧桥接白名单遗漏了 `.meta`；PC 应增加精确十八个文件名：`mcs1.meta` 至 `mcs6.meta`、`mcs101.meta` 至 `mcs106.meta`、`mcs201.meta` 至 `mcs206.meta`，不能放开任意 `.meta`。临时 `.tmp` 文件不作为已完成槽位导出。

元数据为八字节 `EW6MSV1\0`、LE32 schema（读端接受 2/3、写端为 3）、LE32 battle ID、LE32 country（schema 2 是索引、3 是 ID）、LE32 显示场景 ID、LE64 Unix 时间。游戏先读元数据决定槽是否存在，缺它会把已有 `.sav` 当空槽。它没有校验签名，也不表示游戏版本。两文件必须一起保留，战局 `.sav` 不是 HQ117，不能套用 CWS1 HQ 封装。

实际原版 2.9.3、2.9.6 和 Crownless 2.9.21 三份原生库的 meta 读写、槽位 UI、分组路由和字符串五段机器码分别逐字节相同，证据见 `save-slot-metadata-audit.json`。这证明索引协议共同，未证明所有跨版战局本体兼容。返原版仍只合进度，原版底档的槽位对原样保留。正式关保存成功后，重启读档出现黑屏，正在单独定位；本报告不宣称读档成功。


**2.9.37 交接补充：一次性领奖账本**

对照该交接中的 SaveBridge94.allowedName、SaveZip96、SaveFormat150 和 stage_reward2918.c，桌面端新增精确允许 `ew6claims_v1.bin`。它沿用原版记录，不是 Crownless 来源标记；每条完整记录为小端 nonce:u64 / kind:u32 / id:u32，不含 UUID。导出、备份、直导和恢复均保留全部原字节，包括原生代码自行修复的中断尾；不套用 HQ 校验或身份重绑。进度回导只保留原版底档账本。与手机版一致，输入缺席时不凭空删除现有账本，过程文件 .tmp/.baktmp 不导入。`TestClaimLedgerSurvivesTransferAndKeepsOriginalMergeBase` 已通过真实管理器的导出、备份恢复、两种目标直导与进度合并回归。
