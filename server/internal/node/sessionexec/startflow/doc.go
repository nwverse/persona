// Package startflow admits session starts, orders retries and commits the binding
// returned by the selected driver. Its state lives for one node connection.
// Resident request receipts survive that connection.
//
//persona:layer application
package startflow
