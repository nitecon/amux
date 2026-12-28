package conversation

// Append identifies one durable entry independently of the connection used to
// send it. The execution is authenticated when the socket is opened.
type Append struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	Event      Event  `json:"event"`
}

type AppendReceipt struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	Sequence   int64  `json:"sequence,omitempty"`
	Status     int    `json:"status"`
}
