package wire

import "fmt"

// maxSudoBytes bounds the password an operator may send. It is a password, not
// a payload. The frame codec caps strings at maxString, so a longer password is
// refused here before it can be truncated into a wrong one.
const maxSudoBytes = 512

// SudoCmd carries an operator-supplied password so an agent that runs without
// root can elevate itself and stay elevated for later nginx work. The password
// only lives in the agent's memory; it is never written to disk or logged.
type SudoCmd struct {
	Password string
}

func (m SudoCmd) Marshal() []byte {
	var w writer
	w.str(m.Password)
	return w.b
}

func (m *SudoCmd) Unmarshal(b []byte) error {
	r := reader{b: b}
	m.Password = r.str()
	if r.err == nil && len(m.Password) > maxSudoBytes {
		r.err = fmt.Errorf("wire: sudo password too large (%d)", len(m.Password))
	}
	return r.err
}

// SudoAck reports whether the agent accepted the password.
type SudoAck struct {
	OK      bool
	Message string
}

func (m SudoAck) Marshal() []byte {
	var w writer
	if m.OK {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.str(m.Message)
	return w.b
}

func (m *SudoAck) Unmarshal(b []byte) error {
	r := reader{b: b}
	m.OK = r.u8() == 1
	m.Message = r.str()
	return r.err
}
