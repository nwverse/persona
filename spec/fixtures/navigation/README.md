# navigation 领域夹具

本目录固化 `/api/v1/navigation` 在 `navigation_sidebar_visibility_v2` 契约下的跨端侧边栏可见性规则（[#44362](https://github.com/nwverse/persona/issues/44362)、[#44501](https://github.com/nwverse/persona/issues/44501)），供服务端（Go）与 Web、iOS、macOS、Android、HarmonyOS 客户端共同重放验证。

所有页面目录与记录均为人工构造的合成示例，不含真实账号或环境数据。

## 规则清单

| 规则 | 来源 | 覆盖用例 |
| --- | --- | --- |
| 1. 缺省或空的 `sidebar_enabled` 下，全部侧边栏页面（含内置页、侧边栏 `settings` 行与 `p:` 扩展页）默认不出现在侧边栏与「更多」中。 | `docs/protocol/protocol.md` "Navigation"、`server/internal/assistant/navprefs/sidebar.go`、`web/src/lib/sidebar-pages.ts` (`arrangeSections`) | `fresh_account_all_builtin_hidden` |
| 2. 已升级的老账号即便保留历史 `pages`（`order`/`shown`/`hidden`/`groups`/`assign`）与 `sidebar_omitted`，在未显式写入 `sidebar_enabled` 前仍全部隐藏内置页与扩展页；不得从旧 `pages.shown` 自动推断开启。 | `docs/protocol/protocol.md` "Navigation"、`server/internal/assistant/navprefs/navprefs.go` (`Apply`) | `upgraded_account_with_legacy_pages_arrangement_hides_all_builtin` |
| 3. 显式写入 `sidebar_enabled` 的内置页（含 `settings`）与扩展页（`p:<ext>/<page>`）均按既有 `pages` 排序与 `shown`/`hidden`/分组归属渲染；同时命中 `sidebar_omitted` 时仍保持隐藏（omission 优先）。 | `server/internal/assistant/navprefs/sidebar.go` (`EditSidebarEnabled`)、`web/src/lib/sidebar-pages.ts` (`arrangeSections`) | `explicit_opt_in_builtin_and_settings_respects_order_and_groups` |
| 4. 恢复默认写入 `sidebar_enabled: []` 后，所有内置页与扩展页重新回到隐藏状态，且不依赖清空历史 `pages.shown`。 | `server/internal/assistant/navprefs/navprefshttp/routes.go`、`web/src/views/settings-v2/AppearancePagesCard.tsx` | `reset_clears_sidebar_enabled_and_restores_all_builtin_hidden` |
| 5. 显式写入 `sidebar_enabled` 的扩展页按既有分组/显示配置进入主列表或「更多」；未写入 `sidebar_enabled` 或同时命中 `sidebar_omitted` 的扩展页保持隐藏。 | `server/internal/assistant/navprefs/sidebar.go` (`EditSidebarEnabled`)、`web/src/lib/sidebar-pages.ts` (`arrangeSections`) | `explicit_opt_in_extension_pages_respects_groups_and_omission` |

## JSON 结构与缺省语义

`sidebar-default-hidden.json` 采用顶层 `{"version": 1, "capability": "navigation_sidebar_visibility_v2", "description": "...", "cases": [...]}`：

- `cases[].name`：领域内唯一的英文 `snake_case` 用例名。
- `cases[].description`：中文一句话规则说明。
- `cases[].source`：规则出处（文档章节、Go 与 Web 实现路径）。
- `cases[].input.catalog`：当前账号/环境可用的导航页面目录，元素为 `{"k": "<key>", "group"?: {"id": "<id>", "title": "<title>"}}`。
- `cases[].input.record`：`/api/v1/navigation` 返回的 `navprefs.Record` 子集，可包含 `pages`、`sidebar_omitted`、`sidebar_enabled`；省略字段等价于未配置（`sidebar_enabled` 缺失与 `[]` 均视为无页面显式开启，但 Go 层仍保留 `nil` 与空切片在部分写入 `Apply` 中的区分）。
- `cases[].expected`：
  - `shown`：侧边栏主列表（所有分组展开后按顺序）渲染的页面 key 列表。
  - `more`：「更多」折叠区按顺序渲染的页面 key 列表。
  - `visible_keys`：侧边栏与「更多」中全部可见页面的规范化顺序 key 列表。

## 比较方法与验证命令

- 比较方法：按数组顺序精确比对 `shown`、`more`、`visible_keys`；服务端同时校验每个用例的 `input.record` 满足 `navprefs.Record.Check()`。
- 服务端（Go）：`cd server && go test -count=1 ./internal/assistant/navprefs -run TestSidebarDefaultHiddenFixture`
- Web（TypeScript / Vitest）：`cd web && npx vitest run src/lib/ui-placements-behavior-fixtures.test.ts`

## 新增用例

新增跨端可见性规则或边界场景（例如别名规范化、扩展页与内置页混合隐藏）时，在 `sidebar-default-hidden.json` 的 `cases` 中补充带完整 `name`、`description`、`source`、`input`、`expected` 的条目，更新本 README 的规则清单，并同时运行上述 Go 与 Web 校验命令确认一致。

## Extension badges in navigation: `extension-badges.json`

Which badges of extension pages (`nav_page`) count in navigation once the owner can turn one extension's badge off ([#53043](https://github.com/nwverse/persona/issues/53043), `docs/extensions/extensions.md` "Badges"). The manager and every app replay it. All extensions are made up.

| Rule | Cases |
| --- | --- |
| 1. Without a saved preference every badge counts: numbers add up, and words alone are a dot. | `no_preference_counts_every_badge` |
| 2. `badge_off` leaves out the number and the dot of every page of that extension, and of no other. | `turned_off_number_is_left_out`, `every_page_of_the_extension_is_left_out`, `turned_off_number_reveals_the_dot_of_a_word`, `turned_off_word_leaves_no_dot`, `everything_turned_off` |
| 3. An event changes the badge of the page it names, and the preference of the whole extension only when it has `badge_off`. | `badge_update_does_not_turn_it_back_on`, `badge_update_repeats_the_preference`, `turning_it_off_elsewhere_applies_to_every_page_at_once` |
| 4. The badge keeps updating while it is off, so turning it on shows what it is now. | `turning_it_back_on_shows_the_latest_value`, `badge_cleared_while_off_stays_empty` |

- `input.places` are `nav_page` entries as `GET /api/v1/extensions/-/ui` answers them. `input.events`, when present, are `extension_ui` events to apply in order. An absent `badge` is none, and an absent `badge_off` in a place is `false`.
- `expected.entries` is the badge text that navigation may show for `<extension>/<page>`, with `""` for none. A client that draws a word as a dot draws one for any text that is not a number.
- `expected.total` is the one number (`count`) or dot (`dot`) of a client that adds all pages up, such as on Settings. A client without such a total checks `entries` only.

Run it with `cd server && go test ./internal/extmgr/navbadge -run TestSharedFixture`, and in each client with the tests that read the file (`grep -rl extension-badges.json web/src android apple harmony`). A new rule needs a case here, a row above, and the same runs.
