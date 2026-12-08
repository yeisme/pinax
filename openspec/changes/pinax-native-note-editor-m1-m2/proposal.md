## Why

DriveBridge 的原生笔记工作台需要从 Pinax 读取整篇文稿的统计、目录位置和结构化检索结果，并在用户确认后保存编辑。Pinax 拥有 Markdown、revision 和操作回执。

## What Changes

- 在普通 reader 路由添加文稿元信息、UAX #29 统计、搜索过滤器和可选的编辑器节点词汇。
- 在原有 writer 提案和确认接口增加按对象与版本绑定的正文替换请求，复用快照、操作锁、ledger 和记录事件。

## Impact

涉及本仓的 render、index、app、HTTP、transport catalog 和 Go SDK。DriveBridge 消费方按接口文档联调。接口及落盘验收使用临时 vault。
