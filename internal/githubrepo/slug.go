package githubrepo

import (
	"regexp"
	"strings"
)

var (
	ownerPattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,37}[a-zA-Z0-9])?$`)
	repoPattern  = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,100}$`)
)

func ValidSlug(fullName string) bool {
	owner, repo, ok := strings.Cut(fullName, "/")
	return ok && ownerPattern.MatchString(owner) && repoPattern.MatchString(repo) && repo != "." && repo != ".."
}
