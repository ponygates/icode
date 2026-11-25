package pagination

// TotalPages returns the number of pages required for total items.
func TotalPages(total, perPage int) int {
	if total <= 0 || perPage <= 0 {
		return 0
	}
	return total / perPage
}
