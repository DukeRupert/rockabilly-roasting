package api

// Writes. Every write route takes an Idempotency-Key header: a retry with
// the same key gets the same answer and writes once, and the same key with a
// different request is a 409. A route whose entry says DryRun also takes
// ?dry_run=1, which runs the write in a transaction that is rolled back,
// customer emails with it (they are queued in the same transaction), and
// answers what it would have written. Ported from hiri-core.

// IdempotencyKeyHeader is the header every write takes.
const IdempotencyKeyHeader = "Idempotency-Key"

// MaxIdempotencyKeyLen is the longest key accepted.
const MaxIdempotencyKeyLen = 255

// ReplayedHeader is set, to "true", on an answer replayed for a key that was
// used before.
const ReplayedHeader = "Idempotent-Replayed"

// Result is what a write answers with. Only this package's types implement
// it, so a write cannot answer with a domain type.
type Result interface{ apiResult() }

// WriteResult is every write's answer.
type WriteResult[T Result] struct {
	// DryRun is true when nothing was kept: Result is what would have been.
	DryRun bool `json:"dry_run"`
	Result T    `json:"result"`
}
