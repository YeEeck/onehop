# 01: 帧宽高与列对齐，右端的第二个读数不再被裁

**What to build:** 在真终端（WindTerm + tmux）里，TUI 的每一行都不超过终端宽度、整帧不超过终端高度；列表行正好占满终端宽度，`握手`/`经节点` 两个列标题各自压在自己那一列的右边缘上；列表填满时标题区仍然在最上面，滚动指示占用状态栏上方的那一行；状态栏永远完整给出光标节点的两个读数，包括节点名带国旗等 emoji 的情形。宽度只按渲染器（bubbletea → x/ansi → uniseg）的口径计算，不再受 `LANG` / `RUNEWIDTH_EASTASIAN` 影响。

**Blocked by:** 无

**Status:** ready-for-agent

- [x] 帧的每一行 `ansi.StringWidth <= width`，整帧行数 `<= height`（`height >= 11`）；标题三行、列标题、状态栏、帮助行永远在场。
- [x] 列表行正好 `width` 格；`经节点` 的数字结束在最后一格，`握手` 的数字与标签结束在同一格。
- [x] 列表比窗口长时，滚动指示占用状态栏上方那一行；列表不溢出时那一行是空行（视觉与原来一致）。
- [x] 状态栏在 120 列、光标节点名带国旗时正好 `width` 格，并以完整的 `经节点 245ms` 结尾。
- [x] `spread` 量的是文本宽度而不是转义序列：真终端里 `监听 …` 贴右边缘。
- [x] 窄终端先丢地址列、再丢类型列，节点名不低于 10 格；窄到连固定列都放不下时整行截断，绝不溢出。
- [x] 所有宽度计算（TUI、实时流量行、`onehop list`）统一走 `charmbracelet/x/ansi`，与渲染器一致。
- [ ] 在 WindTerm + tmux 里用真实订阅复核：标题可见、`监听` 贴右、两列标签压在数字上、按 `t` 后 `经节点 …ms` 完整。
- [x] `make test` 全绿且不访问外网。

## Comments

**报告（2026-12-18，WindTerm 的 tmux 里）：** 「感觉还是会有一些 UI、文字错位的情况，并且第二个实际延迟显示不全，后面的 ms 被切掉了。」

**诊断。** 四个彼此独立的缺陷，都只在真终端里可见（测试是非 TTY：lipgloss 不输出颜色，断言又用 go-runewidth，所以一个都抓不到）：

1. 布局用 `mattn/go-runewidth`，渲染器用 `x/ansi`（按字素簇、国旗=2 格）。订阅里每个节点名都以国旗开头（`runtime.yaml` 里是 `"\U0001F1ED\U0001F1F0 香港01 …"`），runewidth 只取簇里第一个非零宽 rune，算 1 格 → 状态行按 `width` 排版、实际 `width+1`，bubbletea 的 `standard_renderer` 用 `ansi.Truncate(line, r.width, "")` 防折行 → 从右边砍掉一格，砍掉的正是最右一段 `经节点 245ms` 的尾巴。`·`、`—`、`●` 这些 ambiguous 字符还会随 locale 变宽窄，所以只有部分行错位。
2. 行宽少算一格：`gaps = 8` 把「四个单空格」都算在行上，但第四个（地址与数字之间）已经包含在 `numericWidth()` 里；行因此是 `width-1`，列标题右对齐到 `width`（78 列实测：行 77、标题 78）。
3. 帧高永远超出：`View` 在列表后多写一个换行，滚动指示又不在 `reservedRows` 里。固定行实际 8 行（标题 3 + 流量位 1 + 列标题 1 + 空行 1 + 状态 1 + 帮助 1），列表满时 9 行，而 `reservedRows = 7`；bubbletea 对超高帧是从顶部丢行，于是标题行永远看不见，列表满时连配置文件名一起丢。
4. `spread()` 把带颜色的 `titleStyle.Render("onehop")` 拼进 `left` 再量宽，真终端里把 ESC 序列也算成格子（每个约 3 格），`监听 …` 被往左拉约 12 格；此前被缺陷 3 掩盖。

**修法。** 宽度口径统一到 `charmbracelet/x/ansi`（`StringWidth` / `Truncate`，与渲染器同一实现），`padRight`/`padLeft` 改成先裁后补，任何定宽格子都不可能撑破行；行预算改成 `rowPlan`（显式列方案，`cells()` 恒等于终端宽度，窄终端按地址→类型的顺序降级）；`reservedRows = 8`，`View` 一行一个部件、无尾随换行，滚动指示搬到 `renderScrollSlot()`；标题第二三行也按宽度截断。回归测试在 `internal/tui/layout_test.go`，全部强制打开颜色（`lipgloss.SetColorProfile(termenv.TrueColor)`），覆盖 20–160 列 × 11–40 行、3/57 个节点、带国旗名字，以及 `245ms` 完整性的直接断言。
