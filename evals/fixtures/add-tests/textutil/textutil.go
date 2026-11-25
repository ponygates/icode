package textutil

import "strings"

// WordCount counts whitespace-separated words.
func WordCount(text string) int { return len(strings.Fields(text)) }

// ReverseWords reverses word order while preserving each word.
func ReverseWords(text string) string {
	words := strings.Fields(text)
	for left, right := 0, len(words)-1; left < right; left, right = left+1, right-1 {
		words[left], words[right] = words[right], words[left]
	}
	return strings.Join(words, " ")
}
