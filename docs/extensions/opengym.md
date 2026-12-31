# Check why a workout is missing

First check whether openGym shows an older workout or has never loaded data.
If it has never connected, verify the [server address and API token settings](../../extensions/opengym/persona-extension.json).

If earlier workouts are visible, check the refresh interval and the most recent failure
message before reconfiguring the connection. The extension can keep showing earlier data
when the latest read fails.

[Examples of stale data and connection errors](../../extensions/opengym/explain_test.go)
