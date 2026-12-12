package protocol

// Input is what a user (or a channel, or a delegating agent) sends into a Run.
type Input struct {
	Messages []Message
	// Context is the assembled world-state for this turn (see package
	// assembly). It is per-turn by design: a static projection at session
	// start cannot keep the agent informed on turn 30. Drivers deliver it
	// through their native prompt channel; empty means "no extra context".
	Context string
}

type Message struct {
	Role    string // "user", "system"
	Content []Block
}

type BlockType string

const (
	BlockText    BlockType = "text"
	BlockImage   BlockType = "image"
	BlockFileRef BlockType = "file_ref"
)

type Block struct {
	Type     BlockType
	Text     string // BlockText
	MIMEType string // BlockImage
	Data     []byte // BlockImage, inline
	Path     string // BlockFileRef
}
