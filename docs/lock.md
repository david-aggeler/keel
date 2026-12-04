# Named process locks

Package `github.com/david-aggeler/keel/lock` coordinates processes on one
machine with Linux `flock`. Consumers choose the directory and lock names; the
package contains no registry of consumer resources.

```go
options := lock.Options{
	Dir:            "/run/my-service/locks",
	MaxWait:        30 * time.Second,
	ReportInterval: 5 * time.Second,
	TokenEnv:       "MY_SERVICE_LOCK_TOKEN",
	Holder: lock.Holder{
		PID:   currentPID,
		Label: "migration",
		RunID: runID,
	},
	Logger: logger,
}

handle, err := lock.Acquire(ctx, options, "canonical-stack", lock.Exclusive)
if err != nil {
	var timeout *lock.WaitTimeoutError
	if errors.As(err, &timeout) {
		// timeout.Holder is best-effort diagnostic information.
	}
	return err
}
defer handle.Release()
```

`Exclusive` excludes every other holder. `Shared` holders coexist, but exclude
an exclusive holder. `AcquireSet` takes requests in caller order and closes all
descriptors acquired by that call if a later request fails.

The kernel releases a lock when its descriptor closes or its process exits,
including exit by signal. There is deliberately no force, steal, or path-based
unlock operation. The `<name>.holder.json` sidecar is atomically replaced and
used only for logs and timeout diagnostics; deleting or corrupting it cannot
release or grant a lock.

For a child that participates in work already protected by its parent, set the
consumer-named `TokenEnv` variable to `lock.RenderToken(handles...)`. Re-entry
requires both the lock name and the holder run ID to match. The returned child
handle is non-owning, so releasing it does not close the parent's descriptor.
Treat the rendered token as opaque; its encoding may change between versions.

The package returns an unsupported-platform error outside Linux.
