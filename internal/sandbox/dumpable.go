package sandbox

// ProtectProcess makes the calling process non-dumpable: another process of
// the same user cannot read its memory or /proc/<pid>/environ, which holds
// approk's secrets. It is best effort; the error is returned for a log line.
func ProtectProcess() error {
	return prctl(prSetDumpable, 0)
}
