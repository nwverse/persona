# Choose the target phone and review handoffs

If a task must run on one Android phone, specify its device ID in the task.
An explicit device ID prevents fallback to a different phone.

Without an explicit choice, the online phone that sent the request takes priority
if Persona can control it. Otherwise Persona tries `default_device`. If that device
is unavailable, [another online phone can be selected](../../extensions/persona-phone/app.go).

Check the target before confirming a task. Some steps, such as biometric confirmation,
need you on the phone itself. The handoff timeout controls how long Persona waits
for you, separately from the wait for a task status change.

[Device and timeout settings](../../extensions/persona-phone/persona-extension.json)
