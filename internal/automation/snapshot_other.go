//go:build !linux && !darwin

package automation

import (
	"os"
	"time"
)

func snapshotChangeTime(os.FileInfo) (time.Time, bool) { return time.Time{}, false }
