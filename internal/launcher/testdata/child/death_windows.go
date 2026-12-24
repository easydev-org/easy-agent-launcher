//go:build windows

package main

// Windows uses the launcher's Job Object (KILL_ON_JOB_CLOSE): no child-side
// cooperation is needed.
func watchParentDeath() {}
