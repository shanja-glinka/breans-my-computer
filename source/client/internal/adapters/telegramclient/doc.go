// Package telegramclient implements [orchestration.TelegramClient] over the MTProto library gotd/td.
// The host process ("Breans — My Computer") owns the only instance: one connection, run by one
// long-lived goroutine, and one sealed session file under the host state directory. Every call goes
// through that connection. The package reads no environment: the application key and the state
// directory arrive through [Options].
package telegramclient
