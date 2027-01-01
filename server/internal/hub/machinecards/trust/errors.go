package trust

// Refusal is a refusal of an addition or of a computer's code, with the code and status the API answers.
type Refusal struct {
	status int
	code   string
	err    error
}

func (e *Refusal) Error() string { return e.err.Error() }
func (e *Refusal) Unwrap() error { return e.err }
func (e *Refusal) Code() string  { return e.code }

func Refuse(status int, code string, err error) *Refusal {
	return &Refusal{status: status, code: code, err: err}
}

func (e *Refusal) Status() int { return e.status }
