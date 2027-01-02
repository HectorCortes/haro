//go:build !windows

package statefile

func readBlocked(error) bool { return false }

func renameBlocked(error) bool { return false }
