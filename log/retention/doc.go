// Package retention applies age, size, and compression policies to sets of
// finished files without depending on a log writer.
// A source that changes during compression is kept and retried on the next pass;
// appends through an open descriptor after unlink, and changes between the final
// source check and unlink, are outside the access contract.
// Plan evaluates the same selection without changing files, including lock files.
// Its report is exact for deterministic codecs (including Gzip); consumer codecs
// with non-deterministic output yield estimates when archive size affects the
// size bound. Plan encodes candidates into a discard writer to measure size.
package retention
