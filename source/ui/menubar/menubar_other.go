//go:build !darwin

package menubar

func newPlatformDriver() Driver {
	return nil
}
