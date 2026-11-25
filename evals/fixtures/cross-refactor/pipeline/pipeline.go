package pipeline

import (
	"errors"
	"strings"
)

func Parse(input string) ([]string, error) {
	if strings.TrimSpace(input) == "" {
		return nil, errors.New("empty input")
	}
	return strings.Split(input, ","), nil
}

func Validate(items []string) error {
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return errors.New("blank item")
		}
	}
	return nil
}

func Run(input string) ([]string, error) {
	items, err := Parse(input)
	if err != nil {
		return nil, err
	}
	if err := Validate(items); err != nil {
		return nil, err
	}
	return items, nil
}
