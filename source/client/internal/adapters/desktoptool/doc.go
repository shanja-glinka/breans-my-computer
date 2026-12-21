// Package desktoptool runs the managed agent-desktop 1.4.0 native executable in the user's current GUI session.
// It never installs packages or reads environment variables; configuration and verified paths come from cmd.
// Trusted launchers hold the same GUI lease across observation, action and readback and inherit it in the native executable.
// A protected role can use observation and verified navigation of the mail applications.
// The Desktop Agent never acts on Telegram: a command that names Telegram, or an untargeted command while Telegram is in front, is refused.
package desktoptool
