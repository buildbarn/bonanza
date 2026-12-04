package analysis

// noReferences can be provided to protorecord.NewEmbedded() to embed
// messages that cannot contain any references, either because they are
// lists of scalars, or because they are part of keys of computed
// values, which have no outgoing references.
func noReferences(int) *int {
	panic("message that cannot contain references contains references")
}

// ptrTo returns a pointer to a copy of a value.
func ptrTo[T any](v T) *T {
	return &v
}
