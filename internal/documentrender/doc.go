// Package documentrender supervises a separate local Docker render worker.
// Callers supply approved immutable snapshots and explicit runtime, Unix socket,
// image and manifest pins. The package never approves amounts, numbering or text.
//
// Execution, including preflight and manifest verification, has a 20-second
// deadline. Container cleanup uses an independent five-second deadline and can
// extend a canceled call by that amount. E_CLEANUP_UNCONFIRMED requires operator
// reconciliation; it never represents successful removal or a usable document.
package documentrender
