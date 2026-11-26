// Package mail talks to the engine's dedicated mailbox, never the personal
// one: IMAP (go-imap/v2) polls for Greenhouse 8-character verification codes
// and "thank you for applying" confirmations (SUBMITTED → CONFIRMED), and SMTP
// (net/smtp) sends direct-email applications with the tailored PDF attached.
package mail
