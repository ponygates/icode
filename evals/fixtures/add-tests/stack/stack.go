package stack

// Stack is a last-in, first-out integer stack.
type Stack struct{ values []int }

func (s *Stack) Push(value int) { s.values = append(s.values, value) }
func (s *Stack) Pop() (int, bool) {
	if len(s.values) == 0 {
		return 0, false
	}
	last := len(s.values) - 1
	value := s.values[last]
	s.values = s.values[:last]
	return value, true
}
func (s *Stack) Len() int { return len(s.values) }
