package pricing

func discount(subtotal float64) float64 {
	if subtotal >= 100 {
		return subtotal * 0.1
	}
	return 0
}

func tax(amount float64) float64 { return amount * 0.08 }

func Total(subtotal float64) float64 {
	return subtotal - discount(subtotal) + tax(subtotal-discount(subtotal))
}
