// Package decision holds the rules of the sending engine that need no database: what follows
// a provider's answer, how long to wait, who may receive an email, what an entry point accepts.
//
// Every function is pure. It reads no clock, draws no random number and logs nothing: the time
// and the random part of a delay are arguments. No function panics: a value it does not know
// gets the careful answer, which the tests of each function pin.
package decision
