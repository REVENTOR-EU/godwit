---
status: proposed
---

# `mcp` 角色的访问范围：按账户的允许列表，可细到文件夹和标签，在 core 的查询里执行

今天 `godwit mcp` 能读到 Godwit 同步的每个账户、每个文件夹（#915）。唯一的控制是「允许外部应用和脚本接入」这个总开关：要么 AI 工具看到全部邮件，要么不接。想接 Claude、ChatGPT 的人常常只想让它看一个工作账户或几个项目文件夹，私人邮件不给它。

我们给 `mcp` 角色加一个**访问范围**（见 GLOSSARY）：

- **形状。** 一份按账户的允许列表。每个列入的账户要么「整个账户」，要么只给选中的**文件夹**和**标签**（两者取并集）。一封邮件在范围内，当且仅当它的账户在列表里，并且这个账户是整个给的，或者它至少有一个位置在选中的文件夹里，或者它带着选中的标签。会话在范围内，当且仅当它至少有一封邮件在范围内；会话里只显示在范围内的那几封。
- **默认不变。** 没设范围时（`Settings.MCPScoped` 为假）一切照旧，老用户什么都不用做。设了范围之后，**之后新加的账户不会自动加入**，被删的账户、文件夹、标签随之从范围里消失；列表空了就什么都看不到，不会退回「全部」。范围只会因为用户的操作变宽，不会因为数据变化变宽。
- **只管 `mcp` 角色。** `full` 角色（用户自己的程序、`godwit call`）不受范围约束：它能调用 `SetSettings` 和 `SetMCPScope`，给它设范围拦不住它自己把范围放开。想给自己的脚本限范围的用户，可以让脚本以 `mcp` 角色连接。`ui` 角色（Godwit 自己的界面）、Wit 和插件都不受影响。
- **范围外的东西表现得像不存在。** 范围外的 ID 返回的错误，和一个从没存在过的 ID 完全相同（同一个错误 code、同一段文字）；列表、搜索、计数、联系人、会话里的邮件和草稿都不含范围外的数据，未读数也只数范围内的。
- **只读模式不做。** `mcp` 的写操作只留下本地草稿和本机的回复日期（[0003](0003-no-extension-can-send.md)），能否发送已经由「通过 MCP 发送」决定（[0023](0023-mcp-send-setting.md)）。想要只读的用户把它设为「不允许」即可；草稿写入不出本机。
- **一份全局范围，不按客户端分。** 所有 `mcp` 连接共用同一个 `api-token`，hello 里的 `client` 是客户端自己说的（ADR [0002](0002-single-owner-local-api.md)），Godwit 分不出哪条连接是 Claude、哪条是 Cursor。按客户端分范围留待以后，见下文备选方案。

## 执行点：core 的查询，不在工具里，也不在 rpc 层

范围在拥有者的 core 里执行，`godwit mcp` 进程说了不算：任何拿到 `api-token` 的程序都能直接以 `mcp` 角色连本机 API，绕过 `mcpserver`。

调用来源已经在上下文里：rpcbind 给 `mcp` 连接的上下文放了 `core.WithExternalSource(ctx, core.AuditMCP)`。core 新增一个文件 `core/scope.go`，是范围唯一的实现：

- `s.accessScope(ctx)`：来源是 `mcp` 且设了范围时，返回这次调用的范围（每次调用从库里读，表很小，改了范围不用重连）；其余情况返回 nil，表示不限。
- 几个 SQL 谓词构造器：`scope.accounts(col)`、`scope.threads(alias)`、`scope.messages(alias)`、`scope.drafts(alias)`。nil 范围返回 `1`，范围内的方法把它拼进自己原有的 `WHERE`。

谓词进查询本身，而不是先查出来再检查，原因是「像不存在」要求两条路径完全相同：`GetThread(id)` 加上 `AND <scope.threads("t")>` 之后，范围外的会话和不存在的会话走的是同一个 `len(rows.Values) == 0` 分支，返回同一个错误，不需要每个方法各自记住该返回哪个错误。分页、`limit`、未读数也因此天然只算范围内的。

`mcpserver` 的工具不做任何范围处理。

**防遗漏。** 谓词还是要每个查询自己拼上，漏一个就是泄漏。所以用一个黑盒测试把它钉住（见测试计划第 1 条）：它为 `rpc.mcpMethods` 里的每个方法各有一个调用用例，`mcpMethods` 多了一个没有用例的方法，测试就失败。以后给 `mcp` 开新方法的人必须同时说明它在范围下的行为。

## 各方法和工具在范围下的行为

| core 方法 | MCP 工具 | 范围下的行为 |
| --- | --- | --- |
| `ListAccounts` | `list_accounts` | 只列允许列表里的账户；默认账户不在范围内时，没有账户标为 `default` |
| `ListFolders(accountID)` | `list_folders` | 范围外的账户返回空列表，和不存在的账户一样；只给了部分文件夹的账户只列选中的文件夹 |
| `ListThreads(View)` | `list_threads` | `FolderID` 在范围外时和不存在的文件夹一样；统一收件箱、星标和标签视图加 `scope.threads`；会话的 `Count`、`Unread`、`Participants`、摘要只按范围内的邮件算 |
| `ListMessages(View)` | （白名单里有，工具未用） | 同 `ListThreads`，按 `scope.messages` |
| `GetThread` | `get_thread`、`show_mail` | 会话不在范围内时和不存在一样；`Messages` 只含范围内的邮件；`Drafts` 按 `scope.drafts` 过滤 |
| `GetMessageText` | `get_message`、`show_mail` | 邮件不在范围内时和不存在一样；附件仍只列名字、类型和大小 |
| `Search(accountID, …)` | `search` | `accountID` 在范围外时返回空结果，和不存在的账户一样；全文检索加 `scope.messages` |
| `SearchContacts` | `search_contacts` | 只从范围内的邮件整理联系人；只读通讯录（[0040](0040-readonly-carddav-address-books.md)）只取绑在「整个账户」都在范围内的账户上的那些，不绑账户的通讯录在设了范围时不给 |
| `ListDrafts(accountID)` | `list_drafts` | 按 `scope.drafts`，见下 |
| `GetDraft` | `get_draft`、`show_draft` | 草稿不在范围内时和不存在一样（`errDraftNotFound`） |
| `NewDraft(accountID, mode, src)` | `create_draft` | 新草稿的账户要在范围内，否则 `ErrAccountNotFound`；回复的源邮件要在范围内，否则和不存在一样 |
| `SaveDraft` | `update_draft` | 草稿要在范围内；把发件账户换成范围外的账户返回 `ErrAccountNotFound` |
| `AddAttachmentAt` | `add_draft_image` | 草稿要在范围内 |
| `RequestMCPSend` | `send_draft` | 草稿要在范围内，否则和不存在一样；之后照 [0023](0023-mcp-send-setting.md) |
| `SetThreadDeadline` | `set_reply_deadline` | 会话和它引用的邮件都要在范围内 |
| `SavedViews` | `list_views` | 视图的名字、图标和条件照常列出（它们是用户自己的设置，不是邮件）；未读数只数范围内的会话 |
| `ViewContents`、`ViewGroupPage` | `list_view_threads` | 每个分组只含范围内的会话，计数同样 |

**草稿的范围。** 草稿只存在本地，属于一个账户，没有文件夹。整个账户都在范围内时，这个账户的草稿都在范围内；只给了部分文件夹或标签时，只有源邮件在范围内的回复草稿，以及程序新建的（`mode` 为 `new` 且 `from_program`）草稿在范围内。用户自己在这个账户里写的新草稿不给，因为看不出它和哪部分邮件有关。

**收件人不受范围限制。** 范围限制的是 AI 工具能读到什么，不是草稿能写给谁。发给谁仍然由「通过 MCP 发送」的确认把关。

**ID 本身。** 邮件、会话、草稿的 ID 是全库自增的，模型能从 ID 的间隔推测还有别的数据；这不暴露内容，我们接受。

## 设置界面

放在「智能 › 本机 API」里，「通过 MCP 发送」下面一行：

- 标题「AI 工具能访问的邮件」，选项「全部账户 / 选定的账户」。
- 选「选定的账户」后，下面列出每个账户，前面一个勾选框；勾上的账户右边是「整个账户 / 选定的文件夹和标签」。选后者时展开这个账户的文件夹（按树形，带勾选框）和全部标签。
- 说明：「只对通过 MCP 接入的 AI 工具（如 Claude、ChatGPT）生效，范围外的邮件对它来说不存在。之后添加的账户不会自动加入。」
- 提示（常显，`ToneInfo`）：「能在这台电脑上运行命令的 AI 工具（如 Claude Code、Cursor）和脚本（`godwit call`）可以绕过这个限制。」这是 [0002](0002-single-owner-local-api.md) 的信任边界：同一个系统用户的程序都能读到 `api-token` 并以 `full` 角色连接。范围防的是只能调用 MCP 工具的模型被邮件里的内容诱导，或者用户只是不想让它看到，不防这台电脑上的恶意程序。
- 「本机 API」的页脚 `settings_local_api_foot` 补一句：「可以限定它能访问哪些账户和文件夹。」

`--headless` 下没有设置界面，范围照常生效，用 `full` 角色的 `SetMCPScope` 修改。

## 存储和方法

- 范围存在一张新表 `mcp_scope(account_id REFERENCES accounts ON DELETE CASCADE, folder_id REFERENCES folders ON DELETE CASCADE, label_id REFERENCES labels ON DELETE CASCADE)`：一行 `(a, NULL, NULL)` 表示整个账户，`(a, f, NULL)` 和 `(a, NULL, l)` 表示选中的文件夹和标签。是否限制存在 `Settings.MCPScoped`。外键级联让删账户、删文件夹、删标签自动把对应行去掉，范围只会变窄。
- 不放进设置的 JSON：表里是本机的 ID，跨设备同步（[0039](0039-cross-device-sync.md)）同步设置时，另一台设备上同一账户的 ID 不同。范围是本机的，不同步。
- 新增 `core.Service` 方法 `MCPScope(ctx)` 和 `SetMCPScope(ctx, MCPScope)`，后者在一个事务里写开关和表。两者都进 `full`（`rpcbind/testdata/full_methods.txt`），不进 `mcp`：`mcp` 不能改自己的范围。
- 服务器上改名的文件夹会成为新的一行，原来那行被删，于是它掉出范围；用户要重新勾选。这是失败时收窄，不会意外放宽。

## Egress 和审计

范围只收窄 `mcp` 已有的读写，不新增任何发往外部的请求，也不留下以后会自动外发的状态，所以**不引起 egress**。

但放宽范围让以后的 `mcp` 调用不经用户就能读到更多邮件，性质接近 [0003](0003-no-extension-can-send.md) 说的「授权」。所以和放宽「通过 MCP 发送」一样：`full` 角色调用 `SetMCPScope` 并且放宽了范围时（关掉限制、加账户、把部分账户改成整个账户、加文件夹或标签），审计行和写入在同一个事务里（`apiAudit(ctx, "SetMCPScope", 0)`）；收窄不记。用户在界面上改不记，这和其他设置一致。

范围外的调用不记审计：它们表现得像查了一个不存在的 ID，单独记下来反而说明它存在。

## Considered Options

- **按客户端分别设范围**（Claude 一份、Cursor 一份）：hello 里的客户端名是自报的，同一个 `api-token` 谁都能报任意名字；要做就得给每个客户端单独发 token，`godwit mcp` 带一个 `--profile`，而设置页的「应用」列表（`settings_local_api_connect`）写配置时带上它。工作量大，而且能运行命令的客户端可以改自己的配置。先做一份全局的；以后要做时，表加一列 profile 即可，现有数据就是默认 profile。
- **只读模式**：见上文，已由「通过 MCP 发送 › 不允许」覆盖大半，剩下的草稿写入不出本机。
- **拒绝列表**（选出不给的账户）：之后新加的账户默认就给了 AI 工具，用户加了私人账户却没想到要回来勾掉。允许列表在出错时收窄。
- **在 `mcpserver` 里过滤**：只有经过 `godwit mcp` 的调用才被过滤，直接以 `mcp` 角色连本机 API 的程序不受限制。
- **在 rpc 层检查参数、过滤结果**（扩展 `MCPAllowed`，按结果里的 `AccountID` 去掉条目）：ID 参数能在一张表里检查，但被拒时返回的是 `ErrForbidden`，和「不存在」分得出来；结果事后去掉会让分页少条、`limit` 不准、未读数和会话里的邮件数仍是全量的，联系人和摘要也没有账户字段可以过滤。
- **把视图作为范围单位**：视图是会变的条件，「回复状态」还取决于会话里别的邮件，用户编辑一个视图就悄悄改了 AI 工具能看到的东西；视图也是跨账户的。范围只用文件夹和标签这类明确的归属，视图照常可读、内容按范围过滤。
- **只做到账户，不做文件夹**：实现小得多（会话属于一个账户，账户谓词只要拼在 `account_id` 上），但 #915 明确要「几个项目文件夹」。这份 ADR 两者都定下来，实现分两步，见下。
- **范围也约束 Wit 和插件**：它们跑在 Godwit 里，用户在界面上直接用，#915 没有要求。`scope.go` 的谓词以后可以给它们复用。

## Consequences

- 实现分两步，各一个 PR：先做账户级（表、`SetMCPScope`、谓词只按账户、设置页只有账户勾选），再做文件夹和标签级（谓词按位置和标签、会话内邮件过滤、草稿规则、设置页展开）。第一步上线后用户就能「只给工作账户」。
- `mcpserver` 的 `instructions` 加一句：「The user may have limited which accounts and folders these tools reach; mail outside that scope does not appear.」让模型知道看不到某些邮件是正常的，不去猜原因；不说范围是什么。`list_accounts` 的描述改为「List the mail accounts these tools can reach」。
- `rpc/roles.go` 的 `mcpMethods` 注释补一句：这些方法只返回用户给的访问范围内的数据（ADR 0045），其余行为不变。白名单本身不变。
- 范围是读控制，不是隔离：同一个系统用户的程序可以用 `full` 绕过。设置页写明这一点。

## 测试计划

1. **黑盒泄漏测试**（`rpcbind/server_test.go`，经本机 API 以 `mcp` 角色调用）：两个账户 A、B，B 的邮件主题、正文、发件人、附件名和草稿里都带一个标记串；范围只给 A。用例表覆盖 `rpc.mcpMethods` 的每个方法（表和白名单不一致就失败）。断言：任何结果里都没有标记串、没有 B 的 ID 和地址；每个以 B 的 ID 为参数的调用，返回的错误和以一个从未存在的 ID 调用时逐字节相同。同一组调用以 `full` 角色能看到 B。
2. **默认不变**：没设范围时，同样的用例在 `mcp` 角色下看到 A 和 B，结果和改动前一致。
3. **失败时收窄**（`core/scope_test.go`）：设了范围后新加的账户不在范围内；删掉唯一列入的账户后 `mcp` 什么都看不到，而不是全部；删掉选中的文件夹或标签后对应邮件掉出范围。
4. **文件夹和标签**（第二步）：同一会话里一封在 INBOX（选中）、一封在已发送（未选）时，`get_thread` 只返回 INBOX 那封，`list_threads` 的计数和摘要只按它算；Gmail 一封邮件在两个标签文件夹各有一个位置，其中一个被选中时它在范围内（`testmail` 的 Gmail 假服务器）；带选中标签的邮件在未选文件夹里也在范围内；草稿规则（源邮件在范围内的回复、程序新建的、用户自己新建的）各一例。
5. **写操作**：`create_draft` 不带 `account_id` 且默认账户在范围外时，返回「no default account」；回复范围外的邮件、`update_draft` 改成范围外的发件账户、`send_draft` 和 `add_draft_image` 指向范围外的草稿、`set_reply_deadline` 指向范围外的会话，都和不存在一样，且什么都没写。
6. **联系人**：只在 B 的邮件里出现过的地址，`search_contacts` 搜不到；绑在 B 上的通讯录和不绑账户的通讯录在设了范围时都不出现。
7. **审计**：`full` 调用 `SetMCPScope` 放宽时写一行审计，收窄不写；`ui` 角色不写；`mcp` 调用 `SetMCPScope` 被拒（`rpcbind/testdata/full_methods.txt` 列入、`mcpMethods` 不含）。
8. **设置页**（`app/settings_test.go` 的现有接缝）：切到「选定的账户」、勾选账户和文件夹后保存，`SetMCPScope` 收到对应的范围；重新打开设置页显示保存的范围；提示文案在。

## 需要维护者拍板的问题

1. **`full` 是否不受范围约束？** 推荐：是。`full` 能改设置，给它设范围不起作用，反而让人以为脚本也被限住了；想限范围的脚本用 `mcp` 角色。
2. **只读模式要不要做？** 推荐：不做，由「通过 MCP 发送 › 不允许」覆盖；有用户要求禁止写草稿时再加。
3. **按客户端分范围要不要在这一版做？** 推荐：不做，先一份全局范围；客户端身份是自报的，要做得先有按客户端的 token。
4. **文件夹和标签级是否和账户级一起发？** 推荐：分两个 PR，账户级先发；ADR 两者都定下来，以免第一步的存储和 API 堵住第二步。
5. **视图能否作为范围单位？** 推荐：不能；视图可读、内容按范围过滤。
6. **不绑账户的只读通讯录在设了范围时给不给？** 推荐：不给，宁可少给联系人；它们不属于任何账户，用户没法在范围里表达。
7. **放宽范围要不要记审计？** 推荐：`full` 放宽时记，和「通过 MCP 发送」放宽一致；收窄和界面修改不记。
8. **要不要告诉模型存在范围？** 推荐：`instructions` 里说一句「可能被限制了」，不说范围是什么，免得模型把看不到的邮件当成同步出错。
