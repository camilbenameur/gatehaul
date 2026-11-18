package gate

// Counts is what a test report says: tests that passed, failed and were
// skipped. A skipped test did not run, so it is not part of Executed.
type Counts struct {
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}

// Executed is the number of tests that really ran.
func (c Counts) Executed() int { return c.Passed + c.Failed }
