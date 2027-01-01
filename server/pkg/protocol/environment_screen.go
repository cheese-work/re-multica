package protocol

import "time"

const (
	PendingWorkKindScreen        = "environment_screen"
	EnvironmentKindAndroidScreen = "android_screen"
	EnvironmentKindAndroidATD    = "android_atd"
	ScreenRequestTimeout         = 5 * time.Second
	MaxScreenFrame               = 4 << 20
)
