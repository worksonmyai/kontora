//go:build !darwin

package config

import "os"

func checkPocketIDFileACL(*os.File) error { return nil }
