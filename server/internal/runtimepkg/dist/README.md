Generated: the runtime packages personad carries (`go generate ./internal/runtimepkg`, which the Dockerfile and the
deploy / publish scripts run before building), the files a runtime's loader imports (docs/integrations/runtimes.md
"Auto-update"): one zstd tar of all of them, and `index.json` with each package's directories in it. The archive's name
is `packages-<hash>.tar.gz` all the same: released programs look for such a name in a new program before they install
it. Only this README is committed.
