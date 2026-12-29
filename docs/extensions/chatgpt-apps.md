# Review an app action before it runs

ChatGPT Apps uses the apps connected to the ChatGPT account you signed in with.
If a tool is missing, check the connected account and refresh the available tools.

Reading data and changing it are separate requests. A write sent as a read is refused.
For a change requested by the assistant, review the app and proposed action on the confirmation card.
If the extension cannot save the approved request ID, it leaves the change unapplied.

[How the card is built](../../extensions/chatgpt-apps/card.go) · [Read and write checks](../../extensions/chatgpt-apps/app_test.go)
