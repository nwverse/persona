{{if eq .Lang "ja"}}方向の OKR 周期と指標・環境系列・測定定義を作成または更新します。新規作成では expected_revision を 0 にし、更新では現在の revision を指定してください。status を active にするには target_accepted が必要です。指標の baseline、target、definition_version と、系列の env_fingerprint、role、正の expected_cadence（ナノ秒）を明示します。自動収集する場合は、バージョン付きの measurement（スクリプト、declared_read_scope、fact_spec、expected_cadence）を下書きし、オーナー承認後に実行します。归因結果や delta を送信しても受け付けられません。{{else if eq .Lang "en"}}Create or update a direction OKR cycle and its metric, environment-series and measurement definitions. Use expected_revision 0 to create and the current revision to update. Activating a cycle requires target_accepted. Give each metric its baseline, target and definition_version, and each series its env_fingerprint, role and positive expected_cadence (nanoseconds). To configure automated collection, draft a versioned measurement definition (script, declared_read_scope, fact_spec and expected_cadence); it runs only after owner approval, and any change requires fresh approval. Producer-supplied attribution state or delta values are not accepted.{{else}}创建或更新方向 OKR 周期及其指标、环境序列和测量定义。新建时 expected_revision 为 0，更新时传入当前 revision。激活周期需要 target_accepted。请明确指标的 baseline、target、definition_version，以及序列的 env_fingerprint、role 和大于 0 的 expected_cadence（纳秒）。如需自动采集，请附带带版本的 measurement 定义（脚本、declared_read_scope、fact_spec 与 expected_cadence），经用户审批后运行，任何修改均需重新审批。不接受上报方自报的归因状态或 delta。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "cycle", "metrics"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 0},
    "cycle": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "title", "phase", "status", "period_start", "period_end"],
      "properties": {
        "id": {"type": "string"},
        "title": {"type": "string"},
        "objective": {"type": "string"},
        "phase": {"type": "string", "enum": ["planning", "tracking", "review", "closed"]},
        "status": {"type": "string", "enum": ["draft", "active", "paused", "completed", "archived"]},
        "period_start": {"type": "string", "format": "date-time"},
        "period_end": {"type": "string", "format": "date-time"},
        "previous_cycle_id": {"type": "string"}
      }
    },
    "metrics": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "title", "direction", "definition_version"],
        "properties": {
          "id": {"type": "string"},
          "title": {"type": "string"},
          "unit": {"type": "string"},
          "statistic": {"type": "string"},
          "direction": {"type": "string", "enum": ["lower_is_better", "higher_is_better"]},
          "baseline": {"type": "number"},
          "target": {"type": "number"},
          "budget_limit": {"type": "number"},
          "definition_version": {"type": "string"},
          "measurement_scope": {"type": "string"},
          "ratio_scope": {
            "type": "object",
            "additionalProperties": false,
            "required": ["numerator_id", "denominator_id"],
            "properties": {
              "numerator_id": {"type": "string"},
              "denominator_id": {"type": "string"},
              "population_id": {"type": "string"}
            }
          },
          "noise_policy": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "absolute_threshold": {"type": "number", "minimum": 0},
              "relative_threshold": {"type": "number", "minimum": 0},
              "min_sample_count": {"type": "integer", "minimum": 0},
              "confirmation_windows": {"type": "integer", "minimum": 0}
            }
          }
        }
      }
    },
    "series": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "metric_id", "env_fingerprint", "role", "expected_cadence"],
        "properties": {
          "id": {"type": "string"},
          "metric_id": {"type": "string"},
          "env_fingerprint": {"type": "string"},
          "role": {"type": "string", "enum": ["primary", "control", "history"]},
          "baseline_observation_id": {"type": "string"},
          "expected_cadence": {"type": "integer", "minimum": 1},
          "stale_after": {"type": "integer", "minimum": 0}
        }
      }
    },
    "measurement": {
      "type": "object",
      "additionalProperties": false,
      "required": ["version", "expected_cadence", "declared_read_scope", "script", "fact_spec"],
      "properties": {
        "version": {"type": "string"},
        "expected_cadence": {"type": "integer", "minimum": 300000000000},
        "declared_read_scope": {
          "type": "array",
          "minItems": 1,
          "items": {"type": "string"}
        },
        "script": {
          "type": "object",
          "additionalProperties": false,
          "required": ["interpreter", "source", "directory", "timeout_seconds"],
          "properties": {
            "machine_id": {"type": "string"},
            "interpreter": {"type": "string", "enum": ["/bin/sh"]},
            "source": {"type": "string"},
            "args": {"type": "array", "items": {"type": "string"}},
            "directory": {"type": "string"},
            "timeout_seconds": {"type": "integer", "minimum": 1, "maximum": 120}
          }
        },
        "fact_spec": {
          "type": "object",
          "additionalProperties": false,
          "required": ["version", "row_key", "population_id", "columns", "reductions"],
          "properties": {
            "version": {"type": "string"},
            "row_key": {"type": "string"},
            "population_id": {"type": "string"},
            "columns": {"type": "array", "minItems": 1, "items": {"type": "object"}},
            "reductions": {"type": "array", "minItems": 1, "items": {"type": "object"}}
          }
        }
      }
    }
  }
}
```
