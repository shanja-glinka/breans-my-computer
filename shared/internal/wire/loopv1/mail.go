package loopv1

// ToolMail lets the owner's personal assistant read the owner's mailboxes and prepare a letter the owner sends with a press (IMPL-123,
// D-225 item 8). Its arguments are mailv1.Args, which have no way to send. It is optional in a frozen catalogue and rides in the same ones as
// [ToolCalendar].
const ToolMail = "mail"
