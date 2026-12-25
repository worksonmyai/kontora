package configload

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTelegramReviewHandler(t *testing.T) {
	dir, err := filepath.Abs("../../plugins")
	require.NoError(t, err)
	load := func(handler string) error {
		_, err := LoadReader(strings.NewReader(fmt.Sprintf(`plugins_dir: %q
agents: {claude: {binary: claude}}
plugins: {reviews: {package: telegram-review}}
notifications:
  channels:
    personal: {type: telegram, secret_env: TOKEN, chat_id: "5", review: {allowed_user_ids: ["5"], handler: %s}}
`, dir, handler)))
		return err
	}
	require.NoError(t, load("reviews/outcome"))
	require.ErrorContains(t, load("reviews/other"), `"reviews/other"`)
	require.ErrorContains(t, load("other/outcome"), `plugin "other" is not configured`)
}
