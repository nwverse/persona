package main

// waitForTestBackground makes an app quiescent before a test reads process-wide
// cache counters. DrainPublish waits for publication and served builds, but a
// recall index can finish afterwards and kick one more served rebuild; wait for
// the index and then drain that final rebuild as well.
func waitForTestBackground(a *app) {
	if a == nil {
		return
	}
	a.DrainPublish()
	a.waitRecallIndexBuild()
	a.waitWirePlaces()
	a.DrainPublish()
}
