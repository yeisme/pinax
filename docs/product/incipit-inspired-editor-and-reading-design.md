# Pinax 面向原生笔记工作台（DriveBridge GPUI）的协同与合同演进设计

- **文档状态**：Design Baseline（设计协同稿，待按 OpenSpec 立项实施）
- **日期**：2026-12-05
- **所属 Owner**：`cli/pinax`（Markdown vault 真源、UUIDv7 身份、SQLite/GORM 索引、关系与 Proof Loop 写入门）
- **对应前端宿主设计**：[DriveBridge 原生笔记与知识空间设计方案](../../../drivebridge/docs/design/2026-12-05-pinax-native-note-workspace-design.md)
- **合规红线**：仅吸收公开交互与能力概念；**严禁复制、直译或引入任何 AGPL-3.0 源码（如 `caelyreth/incipit`）**；Go 侧若引入第三方能力，仅限已核验的 **MIT / Apache-2.0 / BSD** 库。

---

## 1. 定位重申：Pinax 做什么、不做什么

- **Pinax 是笔记真源与安全控制面**：拥有 Markdown 文件、`object_id` 身份、索引投影、wikilink/backlink、数据库视图、版本快照、备份/恢复、CLI/MCP 与 `/v1/reader` 公开 HTTP 合同。
- **Pinax 不自建重型桌面 GUI**：原生桌面阅读与无摩擦写作界面由 `cli/drivebridge`（Rust + GPUI `0.2.2`）承接，避免维护双套桌面壳（也不引入 `evil-mygo` 作为 Pinax 独立桌面壳）。

---

## 2. 为支撑高质感原生前端交互，Pinax 需补齐的 6 项合同能力

对照 DriveBridge 原生笔记空间（原野/列表/分栏书桌/页边目录刻度/无摩擦编辑）的需求，Pinax 现有 [human-reading-api.md](../interfaces/human-reading-api.md) 与 [human-reading-write.md](../interfaces/human-reading-write.md) 已覆盖 80% 底座，建议按以下增量补齐（均保持向后兼容、GORM 持久化、零硬编码 SQL）：

| 序号 | 能力项 | 目标合同位置 | 核心设计要点 |
| :---: | :--- | :--- | :--- |
| **1** | **严格区分「阅读时间」与「真实编辑时间」** | `NoteCard` & `DocumentMeta` | 打开笔记、读取 `/v1/reader/notes/{id}/document`、移动光标**绝不**更新 `updated_at`；由客户端（DriveBridge）本地维护 `last_viewed_at`，Pinax 只记录真实内容变更 `updated_at` 与 `created_at` |
| **2** | **文稿信息与 UAX #29 精确统计** | `/v1/reader/notes/{id}/meta`（或扩展 `DocumentPage.stats`） | 返回 `created_at`、`updated_at`、`revision`、`object_id`、归属项目/目录标签、出链/反链数，以及基于 **UAX #29**（可引入 MIT 许可 `github.com/clipperhouse/uax29/v2`）的精确中英文字符/词数与代码块行数统计，供 `Cmd/Ctrl+Shift+I` 弹层消费 |
| **3** | **结构化搜索查询 DSL** | `/v1/reader/search?q=...` | 在现有关键词检索上扩展确定性前缀过滤器：`$tag:<t>`、`$in:<project|folder>`、`$updated:<7d|30d|YYYY-MM>`、`$words:>N`、`$has:image|code|formula|table`、`$task:open|done`，纯本地索引过滤（零模型调用），支持与原野（Field）/列表（List）视图联动 |
| **4** | **大纲轻投影（供页边目录刻度）** | `DocumentPage.outline` | 现有 `outline` 已绑定 `revision` 与稳定 `anchor`；补充每条标题的 `level`（1–6）与归一化文档位置权重 `position_ratio`（`0.0..1.0`），让 GPUI 页边目录刻度无需预先拉取全篇分页即可准确绘出刻度比例 |
| **5** | **公式/代码元信息标注（可选扩展）** | `DocumentNode` | `DocumentNode` 显式区分 `math_inline` / `math_block`（保留原始 TeX/Typst 源码供客户端渲染）与 `code` 节点的 `language` / `inferred_language` 字段，禁止在服务端执行任何代码或外链拉取 |
| **6** | **原子编辑保存与冲突保护** | `human-reading-write` HTTP 端点 | 补齐面向人类编辑器的受监督写回通道：必填 `object_id + expected_revision + idempotency_key`，写入前强制生成快照与 Proof Receipt；遇到外部改动返回 `409 revision_conflict`（附 `current_revision`），绝不静默覆盖 |

---

## 3. Go 侧可选 MIT / Apache-2.0 库评估（零 AGPL 风险）

| 库 | 许可证 | Pinax 适用场景 | 决策建议 |
| :--- | :---: | :--- | :--- |
| `github.com/yuin/goldmark` | MIT | Markdown AST/CST 解析、标题锚点、公式/代码块节点提取 | **优先采用/保持**（CommonMark + CJK 友好） |
| `github.com/clipperhouse/uax29/v2` | MIT | 精确中英混排分词与字数统计 | **推荐引入**（轻量、无 CGO） |
| `github.com/ekesti/limn` | MIT | CLI 终端渲染预览（`pinax note preview`）零依赖词法高亮 | **按需引入**（桌面端高亮仍由 GPUI 侧处理） |
| `github.com/blevesearch/bleve/v2` | Apache-2.0 | 嵌入式全文检索 | **暂不替换**——Pinax 已有 SQLite/GORM 索引体系，应先在现有索引投影上实现 `$tag`/`$has`/`$task` 过滤，避免维护双索引引擎 |
| `github.com/caelyreth/untie` | Apache-2.0 | 纯 Go TeX/Typst 公式渲染 | **按需预留**（仅在 Pinax 静态发布/PDF 导出需要纯 Go 公式渲染时考虑；桌面端由 DriveBridge Rust 侧渲染） |
| `github.com/caelyreth/evil-mygo` | MIT | 纯 Go 原生桌面 UI 框架 | **不引入**——桌面宿主已统一为 `cli/drivebridge`（Rust + GPUI），避免双桌面壳分裂 |

---

## 4. 下一步立项建议

1. 如确认推进 **M1（只读阅读空间接入）**：在 `cli/pinax` 开设 OpenSpec 变更补充 §2 的只读增量字段（`position_ratio`、UAX #29 `stats`、`$tag/$has/$task` 过滤），并在 `cli/drivebridge` 启动 `crates/drivebridge-notes` M1 实现。
2. 如确认推进 **M2（原生无摩擦编辑）**：按 [human-reading-write.md](../interfaces/human-reading-write.md) 落地受监督写回端点，确保一切人类编辑继续受 Proof Loop 与 `expected_revision` CAS 保护。
