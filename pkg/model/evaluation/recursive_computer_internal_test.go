package evaluation

import (
	"fmt"
	"testing"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"
)

type gatherTestKeyState = KeyState[object.LocalReference, model_core.ReferenceMetadata]

// newGatherTestKeyState creates the state of an evaluated key, whose
// key reference sorts by n.
func newGatherTestKeyState(n int, isLookup bool, hoistedVariableDependencies ...*gatherTestKeyState) *gatherTestKeyState {
	ks := &gatherTestKeyState{
		keyReference: object.MustNewSHA256V1LocalReference(fmt.Sprintf("%064x", n), 100, 0, 0, 0),
		isLookup:     isLookup,
		valueState: &variableDependenciesComputedValueState[object.LocalReference, model_core.ReferenceMetadata]{
			hoistedVariableDependencies: hoistedVariableDependencies,
		},
	}
	ks.hasLargeHoistedClosure = hasLargeHoistedClosure(hoistedVariableDependencies)
	return ks
}

// newGatherTestKeyStates creates count keys without any dependencies,
// whose key references sort by first, first+1, and so on.
func newGatherTestKeyStates(first, count int, isLookup bool) []*gatherTestKeyState {
	keyStates := make([]*gatherTestKeyState, 0, count)
	for i := range count {
		keyStates = append(keyStates, newGatherTestKeyState(first+i, isLookup))
	}
	return keyStates
}

// gatherTestDependencies returns the dependencies that a key with a
// reference that sorts by n hoists and nests.
func gatherTestDependencies(n int, directVariableDependencies ...*gatherTestKeyState) (hoisted, nested []*gatherTestKeyState) {
	g := variableDependenciesGatherer[object.LocalReference, model_core.ReferenceMetadata]{
		keyRawReference:             newGatherTestKeyState(n, false).keyReference.GetRawReference(),
		hoistedVariableDependencies: map[*gatherTestKeyState]struct{}{},
		nestedVariableDependencies:  map[*gatherTestKeyState]struct{}{},
	}
	g.gatherDependencies(directVariableDependencies)
	return sortedKeyStates(g.hoistedVariableDependencies), sortedKeyStates(g.nestedVariableDependencies)
}

func TestVariableDependenciesGathererLargeHoistedClosure(t *testing.T) {
	t.Run("SmallClosure", func(t *testing.T) {
		// Nesting a key whose hoisted closure is small copies
		// the closure into the graphlet of the parent.
		leaves := newGatherTestKeyStates(20, maximumNestedHoistedClosureSize-1, false)
		ksDep := newGatherTestKeyState(10, false, leaves...)
		require.False(t, ksDep.hasLargeHoistedClosure)

		hoisted, nested := gatherTestDependencies(100, ksDep)
		require.Empty(t, hoisted)
		require.Equal(t, append([]*gatherTestKeyState{ksDep}, leaves...), nested)
	})

	t.Run("LargeClosure", func(t *testing.T) {
		// Nesting a key whose hoisted closure is large would
		// copy all of it into the graphlet of every parent. It
		// should be hoisted instead, even though its key
		// reference is lower than that of the parent.
		leaves := newGatherTestKeyStates(20, 100, false)
		ksDep := newGatherTestKeyState(10, false, leaves...)
		require.True(t, ksDep.hasLargeHoistedClosure)

		hoisted, nested := gatherTestDependencies(1000, ksDep)
		require.Equal(t, []*gatherTestKeyState{ksDep}, hoisted)
		require.Empty(t, nested)
	})

	t.Run("ClosureIncludesHigherKeys", func(t *testing.T) {
		// Keys in the closure that would be hoisted by the
		// parent because their key reference is higher are
		// counted as well. This makes the outcome independent
		// of the parent.
		leaves := newGatherTestKeyStates(2000, 100, false)
		ksDep := newGatherTestKeyState(10, false, leaves...)
		require.True(t, ksDep.hasLargeHoistedClosure)

		hoisted, nested := gatherTestDependencies(1000, ksDep)
		require.Equal(t, []*gatherTestKeyState{ksDep}, hoisted)
		require.Empty(t, nested)
	})

	t.Run("Boundary", func(t *testing.T) {
		// Nesting may copy up to the limit of keys, including
		// the key itself.
		require.False(t, newGatherTestKeyState(10, false, newGatherTestKeyStates(20, maximumNestedHoistedClosureSize-1, false)...).hasLargeHoistedClosure)
		require.True(t, newGatherTestKeyState(10, false, newGatherTestKeyStates(20, maximumNestedHoistedClosureSize, false)...).hasLargeHoistedClosure)
	})

	t.Run("LookupKeysNotCounted", func(t *testing.T) {
		// Lookup keys are always hoisted, meaning they are never
		// copied into the graphlet of the parent.
		lookups := newGatherTestKeyStates(20, 100, true)
		ksDep := newGatherTestKeyState(10, false, lookups...)
		require.False(t, ksDep.hasLargeHoistedClosure)

		hoisted, nested := gatherTestDependencies(1000, ksDep)
		require.Equal(t, lookups, hoisted)
		require.Equal(t, []*gatherTestKeyState{ksDep}, nested)
	})

	t.Run("NoCascade", func(t *testing.T) {
		// A key that hoists a key having a large closure does
		// not have a large closure itself, as the latter is
		// never copied. Otherwise every key depending on a key
		// with a large closure would end up being hoisted.
		ksLarge := newGatherTestKeyState(10, false, newGatherTestKeyStates(2000, 100, false)...)
		require.True(t, ksLarge.hasLargeHoistedClosure)
		leaves := newGatherTestKeyStates(30, maximumNestedHoistedClosureSize-1, false)
		ksDep := newGatherTestKeyState(20, false, append([]*gatherTestKeyState{ksLarge}, leaves...)...)
		require.False(t, ksDep.hasLargeHoistedClosure)

		hoisted, nested := gatherTestDependencies(1000, ksDep)
		require.Equal(t, []*gatherTestKeyState{ksLarge}, hoisted)
		require.Equal(t, append([]*gatherTestKeyState{ksDep}, leaves...), nested)
	})

	t.Run("SharedClosure", func(t *testing.T) {
		// Keys that are reachable through multiple paths are
		// only counted once.
		leaves := newGatherTestKeyStates(100, 1, false)
		var intermediates []*gatherTestKeyState
		for i := range maximumNestedHoistedClosureSize - 2 {
			intermediates = append(intermediates, newGatherTestKeyState(20+i, false, leaves...))
		}
		ksDep := newGatherTestKeyState(10, false, intermediates...)
		require.False(t, ksDep.hasLargeHoistedClosure)
	})
}
