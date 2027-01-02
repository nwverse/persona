// Package book owns the to-do rows, their history and indexes, and the write, review and plan-approval boundaries.
// Every operation returns detached values; the root assistant never receives the live rows, maps or locks.
//
//persona:layer library
package book
