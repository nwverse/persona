// Package browsercookieswire holds the cookie wire records shared by internal/browsercookies and the computer-use
// node browser module: the CDP cookie response and setCookies payloads and the reduced cookie shape read back from
// the ego browser script. It carries records only and owns no rules.
//
// The contract layer is the repository's designated home for wire-facing records, so the records live here instead
// of wrapping them in a library alias that would hide them from the exported-record ratchet.
//
//persona:layer contract
package browsercookieswire

// CDPFullCookie is the wire shape returned by CDP Storage.getCookies / Network.getAllCookies.
type CDPFullCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	Session  bool    `json:"session"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
	SameSite string  `json:"sameSite"`
}

// RawCookie is what CDP's getAllCookies gives, only the fields the summary and the clear need.
type RawCookie struct {
	Name    string  `json:"name"`
	Domain  string  `json:"domain"`
	Path    string  `json:"path"`
	Expires float64 `json:"expires"`
	Session bool    `json:"session"`
}

// CDPCookie is a cookie as CDP's Network.setCookies takes it.
type CDPCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires,omitempty"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
	SameSite string  `json:"sameSite,omitempty"`
}
