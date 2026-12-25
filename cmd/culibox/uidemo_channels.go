//go:build uidemo

package main

import "os"

// A UI demo of Settings › Telegram and of the chat itself: CuliBox talks to a
// made-up Telegram server (internal/channel/telegram/faketg). Never part of a
// release build.
//
//	CULIBOX_DEMO_TELEGRAM = its address, "http://127.0.0.1:8099" (unset: the real one)

func init() { uidemoTelegram = func() string { return os.Getenv("CULIBOX_DEMO_TELEGRAM") } }
