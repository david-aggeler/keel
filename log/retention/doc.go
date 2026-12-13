// Package retention applies age, size, and compression policies to sets of
// finished files without depending on a log writer.
// A source that changes during compression is kept and retried on the next pass;
// appends through an open descriptor after unlink, and changes between the final
// source check and unlink, are outside the access contract.
package retention
