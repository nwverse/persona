// Package senders owns choosing the identity an Inbox reply is sent from: the sender-selection context carried
// through suggestion confirmation, the GET senders route and the live preparation check that a chosen option is
// still enabled and matches the reply's destination. The actual audited outward send stays with the assistant's
// outbound flow.
//
//persona:layer application
package senders
