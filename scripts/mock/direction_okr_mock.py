"""Lightweight direction OKR and independent observations, MOCK_DIRECTION_OKR=1.

The module serves the new contract:
- GET /api/v1/modules/task-workspace/directions/{id}/okr, optionally with kr_id / metric_id pagination;
- GET /api/v1/modules/task-workspace/okr/overview.

With MOCK_LEADERS=1, the first three leader directions carry three different sample domains
(code refactoring, Japanese learning and personal writing). The task board route is overridden so the
first direction has live tasks that the linked-task zone can resolve. GET /mock/direction_okr counts
every read since /mock/reset; DirectionRowsUITests uses that count because a hidden card is otherwise
indistinguishable from a direction without OKR.
"""
import os
from datetime import datetime, timedelta, timezone

MODE = os.environ.get("MOCK_DIRECTION_OKR", "")
MODULE = "module.task-workspace"
TASK_WORKING = "todo_demo_working"
TASK_ASK = "todo_demo_ask"


def _at(hours=0, minutes=0):
    return (datetime.now(timezone.utc) - timedelta(hours=hours, minutes=minutes)).strftime("%Y-%m-%dT%H:%M:%SZ")


def _note(direction_id, kr_id, index, text):
    return {
        "id": f"note-{kr_id}-{index}",
        "direction_id": direction_id,
        "kr_id": kr_id,
        "text": text,
        "at": _at(hours=index * 6 + 1),
    }


def _point(direction_id, metric_id, index, value, note=None):
    point = {
        "id": f"point-{metric_id}-{index}",
        "direction_id": direction_id,
        "metric_id": metric_id,
        "value": value,
        "at": _at(hours=index * 3 + 1),
    }
    if note:
        point["note"] = note
    return point


def _page(items, query, default_limit=20):
    raw_limit = query.get("limit", [str(default_limit)])[0]
    try:
        limit = max(1, min(100, int(raw_limit)))
    except ValueError:
        limit = default_limit
    try:
        start = int(query.get("cursor", ["0"])[0] or "0")
    except ValueError:
        start = 0
    start = max(0, start)
    chunk = items[start:start + limit]
    response = {"items": chunk}
    next_start = start + len(chunk)
    if next_start < len(items):
        response["next_cursor"] = str(next_start)
    return response


def _samples(lead, name):
    """Return the first three domain samples; later leaders are disabled directions."""
    if lead.endswith("000000000000"):
        kr_id = "kr-refactor-tests"
        notes = [
            _note(lead, kr_id, 0, "Focused suite is green after the migration."),
            _note(lead, kr_id, 1, "Removed the old presentation DSL and its query parameters."),
            _note(lead, kr_id, 2, "Checked the server contract against the Web overview."),
            _note(lead, kr_id, 3, "Updated the mock to paginate notes and readings."),
            _note(lead, kr_id, 4, "No API response changed the linked task IDs."),
            _note(lead, kr_id, 5, "Reviewed the dark-mode card spacing."),
            _note(lead, kr_id, 6, "Added a short placeholder for a deleted task."),
        ]
        quality_points = [_point(lead, "metric-refactor-quality", i, value)
                          for i, value in enumerate([99.46, 99.2, 98.8, 98.4, 98.1, 97.6])]
        regression_points = [_point(lead, "metric-new-regressions", i, value)
                             for i, value in enumerate([0, 0, 1, 0, 2, 1, 3, 2])]
        for i in range(6, 35):
            quality_points.append(_point(lead, "metric-refactor-quality", i, round(97.0 - i * 0.08, 2)))
            regression_points.append(_point(lead, "metric-new-regressions", i, max(0, 4 - i // 8)))
        return {
            "overview": {
                "direction_id": lead,
                "direction_name": name,
                "objective": "在不改变外部行为的前提下，把任务工作台重构为轻量 OKR 与独立观测。",
                "key_results": [
                    {"id": kr_id, "title": "聚焦测试全部通过", "scale": "100%", "status": "met"},
                    {"id": "kr-refactor-contract", "title": "新契约只保留必要字段", "scale": "0–100%", "status": "partial"},
                ],
                "updated_at": _at(hours=1),
                "legacy_changed": True,
            },
            "snapshot": {
                "direction_id": lead,
                "okr": {
                    "direction_id": lead,
                    "revision": 4,
                    "enabled": True,
                    "objective": "在不改变外部行为的前提下，把任务工作台重构为轻量 OKR 与独立观测。",
                    "guardrails": ["不新增方向级红黄绿状态灯、总分或百分比进度条。", "不恢复旧采集、审批或展示 DSL。"],
                    "out_of_scope": ["服务端与 Web 契约改动", "个人任务模型重构"],
                    "key_results": [
                        {
                            "id": kr_id,
                            "title": "聚焦测试全部通过",
                            "scale": "100%",
                            "status": "met",
                            "criteria": ["任务内核测试覆盖分页与身份隔离。", "模拟器检查亮色和暗色截图。"],
                            "linked_task_ids": [TASK_WORKING, "lead_review", "deleted-task-4821"],
                        },
                        {
                            "id": "kr-refactor-contract",
                            "title": "新契约只保留必要字段",
                            "scale": "0–100%",
                            "status": "partial",
                            "criteria": ["删除旧 board 模型和查询参数。", "总览只返回 KR 摘要。"],
                            "linked_task_ids": [TASK_WORKING],
                        },
                    ],
                    "updated_at": _at(hours=1),
                },
                "notes": {
                    kr_id: {"items": notes[:3], "next_cursor": "3"},
                    "kr-refactor-contract": {"items": [], "next_cursor": ""},
                },
                "metrics": {
                    "direction_id": lead,
                    "revision": 2,
                    "enabled": True,
                    "metrics": [
                        {"id": "metric-refactor-quality", "title": "重构测试通过率", "unit": "%",
                         "baseline": 98.0, "target": 99.5},
                        {"id": "metric-new-regressions", "title": "新增回归数", "unit": "个",
                         "baseline": 4, "target": 0},
                    ],
                    "table": {
                        "title": "重构阶段",
                        "columns": ["阶段", "状态", "负责人"],
                        "rows": [["契约切换", "已完成", "前端"], ["测试迁移", "进行中", "iOS"], ["截图验收", "待开始", "设计"]],
                    },
                    "updated_at": _at(minutes=20),
                },
                "points": {
                    "metric-refactor-quality": {
                        "items": quality_points[:30],
                        "next_cursor": "30",
                    },
                    "metric-new-regressions": {
                        "items": regression_points[:30],
                        "next_cursor": "30",
                    },
                },
                "legacy_changed": True,
            },
            "notes": {kr_id: notes},
            "points": {
                "metric-refactor-quality": quality_points,
                "metric-new-regressions": regression_points,
            },
        }

    if lead.endswith("000000000001"):
        kr_id = "kr-japanese-daily"
        notes = [
            _note(lead, kr_id, 0, "今天完成了 N4 第 12 课的语法练习。"),
            _note(lead, kr_id, 1, "跟读两篇短文并记录 20 个生词。"),
            _note(lead, kr_id, 2, "用日语写了三句话总结。"),
            _note(lead, kr_id, 3, "复习了助词「は」和「が」的区别。"),
        ]
        points = [_point(lead, "metric-study-minutes", i, value)
                  for i, value in enumerate([45, 40, 35, 50, 30, 42, 38, 55])]
        return {
            "overview": {
                "direction_id": lead,
                "direction_name": name,
                "objective": "每天持续进行日语阅读、听力与写作练习。",
                "key_results": [
                    {"id": kr_id, "title": "完成当日语法与阅读", "scale": "每日", "status": "partial"},
                    {"id": "kr-japanese-writing", "title": "写一篇短日记", "status": "paused"},
                ],
                "updated_at": _at(hours=4),
                "legacy_changed": False,
            },
            "snapshot": {
                "direction_id": lead,
                "okr": {
                    "direction_id": lead,
                    "revision": 2,
                    "enabled": True,
                    "objective": "每天持续进行日语阅读、听力与写作练习。",
                    "guardrails": ["不以连续天数作为唯一目标。"],
                    "out_of_scope": ["商务日语认证", "翻译工具集成"],
                    "key_results": [
                        {
                            "id": kr_id,
                            "title": "完成当日语法与阅读",
                            "scale": "每日",
                            "status": "partial",
                            "criteria": ["完成一课语法。", "阅读一篇短文并整理生词。"],
                            "linked_task_ids": [TASK_WORKING],
                        },
                        {
                            "id": "kr-japanese-writing",
                            "title": "写一篇短日记",
                            "status": "paused",
                            "criteria": ["至少八句完整日语。"],
                            "linked_task_ids": [],
                        },
                    ],
                    "updated_at": _at(hours=4),
                },
                "notes": {kr_id: {"items": notes[:3], "next_cursor": "3"}},
                "metrics": {
                    "direction_id": lead,
                    "revision": 1,
                    "enabled": True,
                    "metrics": [
                        {"id": "metric-study-minutes", "title": "学习时长", "unit": "分钟",
                         "baseline": 20, "target": 45},
                    ],
                    "table": {"columns": ["星期", "内容"], "rows": [["周一", "语法"], ["周二", "听力"], ["周三", "写作"]]},
                    "updated_at": _at(hours=5),
                },
                "points": {"metric-study-minutes": {"items": points[:30], "next_cursor": ""}},
                "legacy_changed": False,
            },
            "notes": {kr_id: notes},
            "points": {"metric-study-minutes": points},
        }

    if lead.endswith("000000000002"):
        kr_id = "kr-writing-drafts"
        notes = [
            _note(lead, kr_id, 0, "完成了关于重构经验的草稿。"),
            _note(lead, kr_id, 1, "删掉了重复的背景说明。"),
            _note(lead, kr_id, 2, "补充了一个可复现的例子。"),
            _note(lead, kr_id, 3, "邀请编辑检查标题。"),
            _note(lead, kr_id, 4, "按反馈压缩到一千二百字。"),
        ]
        points = [_point(lead, "metric-words", i, value)
                  for i, value in enumerate([1240, 980, 1560, 1100, 1320, 870])]
        return {
            "overview": {
                "direction_id": lead,
                "direction_name": name,
                "objective": "每周完成两篇经过修改的个人写作。",
                "key_results": [
                    {"id": kr_id, "title": "完成两篇初稿", "scale": "2 篇/周", "status": "met"},
                    {"id": "kr-writing-revision", "title": "根据反馈完成修订", "status": "not_met"},
                ],
                "updated_at": _at(hours=8),
                "legacy_changed": True,
            },
            "snapshot": {
                "direction_id": lead,
                "okr": {
                    "direction_id": lead,
                    "revision": 5,
                    "enabled": True,
                    "objective": "每周完成两篇经过修改的个人写作。",
                    "guardrails": ["只写自己确认可以公开的内容。"],
                    "out_of_scope": ["商业化专栏运营", "排版模板重构"],
                    "key_results": [
                        {
                            "id": kr_id,
                            "title": "完成两篇初稿",
                            "scale": "2 篇/周",
                            "status": "met",
                            "criteria": ["每篇有明确主题。", "完成至少一轮自检。"],
                            "linked_task_ids": [TASK_ASK],
                        },
                        {
                            "id": "kr-writing-revision",
                            "title": "根据反馈完成修订",
                            "status": "not_met",
                            "criteria": ["处理编辑提出的全部问题。"],
                            "linked_task_ids": [],
                        },
                    ],
                    "updated_at": _at(hours=8),
                },
                "notes": {kr_id: {"items": notes[:3], "next_cursor": "3"}},
                "metrics": {
                    "direction_id": lead,
                    "revision": 1,
                    "enabled": True,
                    "metrics": [
                        {"id": "metric-words", "title": "单篇字数", "unit": "字",
                         "baseline": 800, "target": 1200},
                    ],
                    "table": None,
                    "updated_at": _at(hours=9),
                },
                "points": {"metric-words": {"items": points[:30], "next_cursor": ""}},
                "legacy_changed": True,
            },
            "notes": {kr_id: notes},
            "points": {"metric-words": points},
        }

    # A real direction with both features turned off: the card must occupy no space.
    return {
        "overview": None,
        "snapshot": {
            "direction_id": lead,
            "okr": {"direction_id": lead, "revision": 0, "enabled": False, "objective": "",
                    "guardrails": [], "out_of_scope": [], "key_results": [], "updated_at": _at(hours=48)},
            "notes": {},
            "metrics": {"direction_id": lead, "revision": 0, "enabled": False, "metrics": [], "table": None},
            "points": {},
            "legacy_changed": False,
        },
        "notes": {},
        "points": {},
    }


def register(d):
    d.help("MOCK_DIRECTION_OKR=1 with MOCK_LEADERS=1: lightweight direction OKR, independent observations and "
           "all-directions overview; GET /mock/direction_okr counts reads")
    if MODE != "1" or not d.hub.MOCK_LEADERS:
        return

    state = {"reads": 0}

    def sample_for(lead):
        return _samples(lead, d.hub.MOCK_DIRECTION_NAMES.get(lead, lead))

    def overview(h, req):
        state["reads"] += 1
        items = []
        for lead in d.hub.MOCK_LEADERS:
            sample = sample_for(lead)
            if sample["overview"] is not None:
                items.append(sample["overview"])
        return h.send_json({"items": items})

    def okr(h, req):
        lead = req.match["id"]
        if lead not in d.hub.MOCK_LEADERS:
            return h.send_json({"error": "no such direction", "code": "direction_not_found"}, 404)

        state["reads"] += 1
        sample = sample_for(lead)
        query = req.query
        kr_id = (query.get("kr_id") or [""])[0]
        metric_id = (query.get("metric_id") or [""])[0]
        if kr_id and metric_id:
            return h.send_json({"error": "kr_id and metric_id are mutually exclusive",
                                "code": "invalid_argument"}, 400)
        if kr_id:
            notes = sample["notes"].get(kr_id, [])
            return h.send_json(_page(notes, query))
        if metric_id:
            points = sample["points"].get(metric_id, [])
            return h.send_json(_page(points, query))
        return h.send_json(sample["snapshot"])

    def board(h, req):
        # The first direction has both a working task and a task waiting for the owner.
        lead = d.hub.MOCK_LEADERS[0]
        counts = {"needs_you": 1, "in_progress": 1, "pending_review": 0, "waiting": 0, "done": 0, "total": 2}
        return h.send_json({
            "status_groups": [
                {"key": "needs_you", "total_count": 1, "visible_count": 1,
                 "entries": [{"todo_id": TASK_ASK}]},
                {"key": "in_progress", "total_count": 1, "visible_count": 1,
                 "entries": [{"todo_id": TASK_WORKING}]},
            ],
            "direction_groups": [{
                "direction_id": lead,
                "label": d.hub.MOCK_DIRECTION_NAMES.get(lead, ""),
                "counts": counts,
                "todo_ids": [TASK_WORKING, TASK_ASK],
            }],
            "pending_decisions": [],
            "sidebar_tree": [],
            "counts": {"needs_you": 1, "in_progress": 1, "open_total": 2},
        })

    def announce():
        """The roster's own module flags, which the iPhone reads before the hello's (TasksDiscovery.module)."""
        state["reads"] = 0
        for manager in d.hub.MANAGERS["list"]:
            flags = manager.setdefault("module_features", ["modules"])
            if MODULE not in flags:
                flags.append(MODULE)

    d.feature("modules", MODULE)
    d.route("GET", r"/api/v1/modules/task-workspace/okr/overview", overview)
    d.route("GET", r"/api/v1/modules/task-workspace/directions/(?P<id>[^/]+)/okr", okr)
    d.route("GET", "/api/v1/modules/task-workspace/board", board)
    d.route("GET", "/mock/direction_okr", lambda h, req: h.send_json(state))
    announce()
    d.on_reset(announce)
