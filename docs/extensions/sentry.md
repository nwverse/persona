# Decide whether to include recent logs

Sentry receives hub error log lines by default. Turn off `include_log_lines` to limit
reports to exceptions, crashes and panics. Review this option before connecting a project
if your logs may include private context.

Use `sample_rate` to reduce the volume of reports. Sampling affects which events get
sent. It does not remove fields from a selected report.

[Reporting options](../../extensions/sentry/persona-extension.json) · [Event construction](../../extensions/sentry/sentry.go)
