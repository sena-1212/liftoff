//go:build !liftoff_test

package dockerrt

func resourceLabels(labels map[string]string) map[string]string { return labels }
