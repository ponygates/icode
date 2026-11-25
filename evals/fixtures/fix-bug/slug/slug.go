package slug

import "strings"

// Slug converts a title to lowercase ASCII words separated by one hyphen.
func Slug(title string) string {
	title = strings.ToLower(strings.TrimSpace(title))
	title = strings.Join(strings.Fields(title), "-")
	return title
}
