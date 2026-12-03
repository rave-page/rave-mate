package sysexec

import "os"

// BackgroundLaunchEnv marks a rave-mate instance started by rave-mate itself (guardian crash
// relaunch), not by the user: its window must come up without taking focus. The self-update and
// GPU-fault relaunches carry selfupdate.AwaitRestartEnv for the same purpose.
const BackgroundLaunchEnv = "RAVE_BG_LAUNCH"

// TakeBackgroundLaunch reads + clears BackgroundLaunchEnv (one-shot; never leaks to children).
func TakeBackgroundLaunch() bool {
	v := os.Getenv(BackgroundLaunchEnv)
	_ = os.Unsetenv(BackgroundLaunchEnv)
	return v == "1"
}
