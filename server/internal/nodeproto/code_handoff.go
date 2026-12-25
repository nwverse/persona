package nodeproto

// CodeHandoff announces every code_handoff.* method (internal/repositorywire code_handoff.go): one commit's files sent
// to another computer, its changes taken back, and the copy deleted.
const CodeHandoff = "code_handoff_v1"

// The two code_handoff.* methods that carry a package's bytes.
const (
	CodeHandoffReadMethod    = "code_handoff.read"
	CodeHandoffReceiveMethod = "code_handoff.receive"
)

func init() {
	Announced = append(Announced, CodeHandoff)
	BulkLane = append(BulkLane, CodeHandoffReadMethod, CodeHandoffReceiveMethod)
}
