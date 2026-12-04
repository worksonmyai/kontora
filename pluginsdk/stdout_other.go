//go:build !darwin && !linux

package pluginsdk

import (
	"errors"
	"os"
)

func redirectStdout() (*os.File, error) {
	return nil, errors.New("Kontora plugin modes require macOS or Linux")
}
