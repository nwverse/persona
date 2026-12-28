# Check the destination of a sidebar link

Use the Persona address that opens in a browser on the computer running Feishu.
If your server address already includes a path prefix, keep it in `hub_url`.
Set `path` to the page below that prefix. Use `/` to open the home page.

If the extension rejects a path, check for a second full URL, a leading double slash
or a parent-directory step. The destination must stay on the same site.

[Link validation examples](../../extensions/feishu-sidebar/link_test.go)
