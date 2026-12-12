package protocol

// Input is what a user (or a channel, or a delegating agent) sends into a Run.
type Input struct {
	Messages []Message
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
