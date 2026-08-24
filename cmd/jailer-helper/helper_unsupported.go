//go:build !linux

package main

import "fmt"

func reconcileJails() error {
	return fmt.Errorf("Firecracker jailer is supported only on Linux")
}

func runJailer(_, _, _ string) error {
	return fmt.Errorf("Firecracker jailer is supported only on Linux")
}

func cleanupJail(_ string) error {
	return fmt.Errorf("Firecracker jailer is supported only on Linux")
}

func stopJail(_ string) error {
	return fmt.Errorf("Firecracker jailer is supported only on Linux")
}
