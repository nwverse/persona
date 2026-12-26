Generated: the runtime packages personad carries (`go generate ./internal/runtimepkg`, which the Dockerfile and the
deploy / publish scripts run before building), the files a runtime's loader imports (docs/integrations/runtimes.md
"Auto-update"). `index.json` names each package's parts; a part is a zstd tar of a package's files under one
directory of integrations/, stored once however many packages take it. Its name is `<directory>-<hash>.tar.gz` all the
same: released programs look for that name in a new program before they install it. Only this README is committed.
