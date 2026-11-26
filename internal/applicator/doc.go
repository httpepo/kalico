// Package applicator submits applications, preferring the most reliable
// channel available:
//
//  1. Direct email (SMTP) when the posting lists an address.
//  2. Deterministic go-rod + stealth adapters for single-page forms
//     (Greenhouse, Lever, Ashby, Workable), with IMAP verification codes.
//  3. An Accessibility Tree + Ollama fallback for unknown fields, accepted
//     only with confidence ≥ 0.80.
//
// Every attempt passes the pre-flight check first: domain whitelist and
// company cooldown before the browser opens; CAPTCHAs, login walls, video or
// test requirements and more than two required free-text answers once the
// page loads. Any of them ends the attempt with a SKIPPED_* status. Pacing
// mimics a human (one application every 20–40 minutes, 45–110 ms per
// keystroke, visible fields only) and a circuit breaker pauses an adapter
// after three consecutive failures.
package applicator
