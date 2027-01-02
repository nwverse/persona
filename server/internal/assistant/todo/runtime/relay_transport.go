package runtime

// RelayTransport is the way of a delivery that a message in a conversation's queue carries, by that message's delivery id.
func RelayTransport(id string) Transport {
	return NewTransport(Relay(), id, "", "")
}
