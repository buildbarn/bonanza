package evaluation_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_evaluation_cache_pb "bonanza.build/pkg/proto/model/evaluation/cache"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/clock"
	"github.com/buildbarn/bb-storage/pkg/program"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// cacheTestStorage is a simple in-memory implementation of an object
// store and tag store. It is used to test that results uploaded into
// the cache by one build can be used by subsequent builds.
type cacheTestStorage struct {
	lock    sync.Mutex
	objects map[object.LocalReference]*object.Contents
	tags    map[[sha256.Size]byte]object.LocalReference
}

func newCacheTestStorage() *cacheTestStorage {
	return &cacheTestStorage{
		objects: map[object.LocalReference]*object.Contents{},
		tags:    map[[sha256.Size]byte]object.LocalReference{},
	}
}

type cacheTestMetadata struct{}

func (cacheTestMetadata) Discard() {}

func (s *cacheTestStorage) CaptureCreatedObject(ctx context.Context, createdObject model_core.CreatedObject[model_core.ReferenceMetadata]) (model_core.ReferenceMetadata, error) {
	s.lock.Lock()
	s.objects[createdObject.Contents.GetLocalReference()] = createdObject.Contents
	s.lock.Unlock()
	return cacheTestMetadata{}, nil
}

func (*cacheTestStorage) CaptureExistingObject(reference object.LocalReference) model_core.ReferenceMetadata {
	return cacheTestMetadata{}
}

func (*cacheTestStorage) ReferenceObject(capturedObject model_core.MetadataEntry[model_core.ReferenceMetadata]) object.LocalReference {
	return capturedObject.LocalReference
}

func (s *cacheTestStorage) ReadObject(ctx context.Context, reference object.LocalReference) (model_core.Message[[]byte, object.LocalReference], error) {
	s.lock.Lock()
	contents, ok := s.objects[reference]
	s.lock.Unlock()
	if !ok {
		return model_core.Message[[]byte, object.LocalReference]{}, status.Error(codes.NotFound, "Object not found")
	}
	return model_core.NewRawMessage(contents), nil
}

func (s *cacheTestStorage) ResolveTag(ctx context.Context, keyHash [sha256.Size]byte) (object.LocalReference, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	reference, ok := s.tags[keyHash]
	if !ok {
		return object.LocalReference{}, status.Error(codes.NotFound, "Tag not found")
	}
	return reference, nil
}

func (s *cacheTestStorage) UpdateTag(ctx context.Context, keyHash [sha256.Size]byte, reference object.LocalReference) error {
	s.lock.Lock()
	s.tags[keyHash] = reference
	s.lock.Unlock()
	return nil
}

// cacheTestClock is a clock whose time can be adjusted by tests.
type cacheTestClock struct {
	clock.Clock
	now time.Time
}

func (c *cacheTestClock) Now() time.Time {
	return c.now
}

// cacheTestComputer is a Computer whose keys are UInt32Values, and
// whose values are UInt32Values as well. The value of each key is
// computed by calling into a function provided by the test. It keeps
// track of the number of times each key is evaluated.
//
// In addition to that, it supports StringValue keys that return the
// value of the key that is requested by the test. Tests should use a
// different StringValue key during every build, so that it is always
// evaluated. This allows tests to observe the value of the requested
// key, regardless of whether it was obtained from the cache.
type cacheTestComputer struct {
	functions map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool)
	root      uint32

	lock        sync.Mutex
	evaluations map[uint32]int
	rootValue   uint32
}

func (*cacheTestComputer) getValue(e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata], key uint32) (uint32, bool) {
	value := e.GetValue(
		model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(
			&wrapperspb.UInt32Value{Value: key},
		)),
		uint32ValueUnmarshaler,
	)
	if !value.IsSet() {
		return 0, false
	}
	return value.Message.(wellknown.UInt32ValueView).GetValue(), true
}

func (c *cacheTestComputer) ComputeValue(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
	if _, ok := decodeTestKey(key).(*wrapperspb.StringValue); ok {
		v, ok := c.getValue(e, c.root)
		if !ok {
			return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
		}
		c.lock.Lock()
		c.rootValue = v
		c.lock.Unlock()
		return protoValue(
			&wrapperspb.UInt32Value{Value: v},
		), nil
	}

	n := decodeTestKey(key).(*wrapperspb.UInt32Value).Value
	c.lock.Lock()
	c.evaluations[n]++
	c.lock.Unlock()

	v, ok := c.functions[n](func(dependency uint32) (uint32, bool) {
		return c.getValue(e, dependency)
	})
	if !ok {
		return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
	}
	return protoValue(
		&wrapperspb.UInt32Value{Value: v},
	), nil
}

func (*cacheTestComputer) ComputeObject(keyFormat model_format.Format, value model_core.TopLevelMessage[[]byte, object.LocalReference]) (any, error) {
	panic("values do not have objects")
}

func (*cacheTestComputer) IsLookup(keyFormat model_format.Format) bool {
	return false
}

// cacheTestHarness can be used to perform successive builds that
// share the same cache.
type cacheTestHarness struct {
	storage                   *cacheTestStorage
	clock                     *cacheTestClock
	graphletReader            model_parser.MessageObjectReader[object.LocalReference, model_evaluation_pb.GraphletView]
	lookupResultReader        model_parser.MessageObjectReader[object.LocalReference, model_evaluation_cache_pb.LookupResultView]
	lookupResultInitialReader model_parser.MessageObjectReader[object.LocalReference, model_evaluation_cache_pb.LookupResult_InitialView]
	keysReader                model_parser.MessageObjectReader[object.LocalReference, list_pb.ListView[model_evaluation_pb.KeysView]]
	cacheDeterministicEncoder model_encoding.DeterministicBinaryEncoder
	cacheKeyedEncoder         model_encoding.KeyedBinaryEncoder
	builds                    int

	// Queues to use for the next build. If unset, build() creates
	// its own.
	queues model_evaluation.RecursiveComputerEvaluationQueues[object.LocalReference, model_core.ReferenceMetadata]

	// If set, called by build() after evaluation completes and
	// before results are uploaded.
	inspect func(recursiveComputer *model_evaluation.RecursiveComputer[object.LocalReference, model_core.ReferenceMetadata])
}

const cacheTestIndirectionMaximumAge = time.Hour

func newCacheTestHarness(t *testing.T) *cacheTestHarness {
	storage := newCacheTestStorage()
	cacheDeterministicEncoder := util.Must(model_encoding.NewEncryptingDeterministicBinaryEncoder(
		bytes.Repeat([]byte{0x42}, 32),
		nil,
	))
	cacheKeyedEncoder := util.Must(model_encoding.NewEncryptingKeyedBinaryEncoder(
		bytes.Repeat([]byte{0x43}, 32),
		nil,
	))
	return &cacheTestHarness{
		storage: storage,
		clock: &cacheTestClock{
			Clock: clock.SystemClock,
			now:   time.Unix(1700000000, 0),
		},
		graphletReader: model_parser.NewParsedObjectReader(
			storage,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](cacheDeterministicEncoder),
				model_parser.NewProtoObjectParser[object.LocalReference, model_evaluation_pb.GraphletView](),
			),
		),
		lookupResultReader: model_parser.NewParsedObjectReader(
			storage,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](cacheKeyedEncoder),
				model_parser.NewProtoObjectParser[object.LocalReference, model_evaluation_cache_pb.LookupResultView](),
			),
		),
		lookupResultInitialReader: model_parser.NewParsedObjectReader(
			storage,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](cacheDeterministicEncoder),
				model_parser.NewProtoObjectParser[object.LocalReference, model_evaluation_cache_pb.LookupResult_InitialView](),
			),
		),
		keysReader: model_parser.NewParsedObjectReader(
			storage,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](cacheDeterministicEncoder),
				model_parser.NewProtoObjectParser[object.LocalReference, list_pb.ListView[model_evaluation_pb.KeysView]](),
			),
		),
		cacheDeterministicEncoder: cacheDeterministicEncoder,
		cacheKeyedEncoder:         cacheKeyedEncoder,
	}
}

func cacheTestKey(n uint32) model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference] {
	return util.Must(
		marshalTestTopLevelAny(
			model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
				&wrapperspb.UInt32Value{Value: n},
			),
		),
	)
}

func cacheTestValue(n uint32) model_core.TopLevelMessage[[]byte, object.LocalReference] {
	return model_core.NewSimpleTopLevelMessage[object.LocalReference](
		marshalTestMessage(&wrapperspb.UInt32Value{Value: n}),
	)
}

func cacheTestKeyReference(n uint32) object.LocalReference {
	return util.Must(model_core.ComputeTopLevelMessageReference(cacheTestKey(n), object.SHA256V1ReferenceFormat))
}

// build performs a single build, using the provided values for keys
// for which overrides are present. It returns the value of the root
// key, and the number of times each key was evaluated.
func (h *cacheTestHarness) build(
	ctx context.Context,
	t *testing.T,
	functions map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool),
	overrides map[uint32]uint32,
	root uint32,
) (uint32, map[uint32]int) {
	computer := &cacheTestComputer{
		functions:   functions,
		root:        root,
		evaluations: map[uint32]int{},
	}
	queues := h.queues
	if queues == nil {
		queues = model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](4).NewQueues()
	}
	recursiveComputer := model_evaluation.NewRecursiveComputer(
		computer,
		queues,
		object.SHA256V1ReferenceFormat,
		testChunkingParameters,
		h.storage,
		h.storage,
		/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("9aa6b4ec3b3a1b6c3c4d7b0b07dcb1f3ee5e2e2a59a4b2e5e1f4e0de8d0e5c1a", 100, 0, 0, 0),
		h.graphletReader,
		h.lookupResultReader,
		h.lookupResultInitialReader,
		h.keysReader,
		h.cacheDeterministicEncoder,
		h.cacheKeyedEncoder,
		h.clock,
		cacheTestIndirectionMaximumAge,
	)

	for key, value := range overrides {
		require.NoError(t, recursiveComputer.OverrideKeyState(cacheTestKeyReference(key), cacheTestValue(value)))
	}

	h.builds++
	probeKeyState, err := recursiveComputer.GetOrCreateKeyState(
		util.Must(
			marshalTestTopLevelAny(
				model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
					&wrapperspb.StringValue{Value: fmt.Sprintf("probe-%d", h.builds)},
				),
			),
		),
	)
	require.NoError(t, err)

	require.NoError(t, program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
		queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
		return recursiveComputer.WaitForEvaluation(ctx, probeKeyState)
	}))
	if h.inspect != nil {
		h.inspect(recursiveComputer)
	}

	// Upload all results into the cache.
	recursiveComputer.GracefullyStopUploading()
	for {
		shouldContinue, err := recursiveComputer.ProcessNextUploadableKey(ctx)
		require.NoError(t, err)
		if !shouldContinue {
			break
		}
	}
	return computer.rootValue, computer.evaluations
}

func TestRecursiveComputerCache(t *testing.T) {
	ctx := context.Background()

	// Keys for which overrides are provided.
	const keyA, keyB, keyC = 1, 2, 3
	// Key that is requested.
	const keyRoot = 100

	t.Run("StableDependencies", func(t *testing.T) {
		// The root key always depends on the same set of keys.
		// Results for different values of these keys may be
		// stored in the cache simultaneously.
		h := newCacheTestHarness(t)
		functions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){
			keyRoot: func(get func(uint32) (uint32, bool)) (uint32, bool) {
				a, okA := get(keyA)
				b, okB := get(keyB)
				return a + b, okA && okB
			},
		}

		for _, step := range []struct {
			a, b, value uint32
			expectHit   bool
		}{
			{a: 1, b: 2, value: 3, expectHit: false},
			{a: 1, b: 2, value: 3, expectHit: true},
			{a: 5, b: 2, value: 7, expectHit: false},
			{a: 1, b: 2, value: 3, expectHit: true},
			{a: 5, b: 2, value: 7, expectHit: true},
		} {
			value, evaluations := h.build(ctx, t, functions, map[uint32]uint32{keyA: step.a, keyB: step.b}, keyRoot)
			require.Equal(t, step.value, value)
			if step.expectHit {
				require.Zero(t, evaluations[keyRoot], "a=%d b=%d", step.a, step.b)
			} else {
				require.NotZero(t, evaluations[keyRoot], "a=%d b=%d", step.a, step.b)
			}
		}
	})

	t.Run("ManyDependencies", func(t *testing.T) {
		// The root key depends on so many keys that the lists
		// of keys stored in the initial lookup result don't fit
		// inline, causing them to be spilled. Subsequent builds
		// should still be able to obtain cache hits.
		h := newCacheTestHarness(t)
		const firstDependency, dependenciesCount = 1000, 1000
		functions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){
			keyRoot: func(get func(uint32) (uint32, bool)) (uint32, bool) {
				sum, ok := uint32(0), true
				for key := uint32(firstDependency); key < firstDependency+dependenciesCount; key++ {
					value, okValue := get(key)
					sum += value
					ok = ok && okValue
				}
				return sum, ok
			},
		}
		overrides := map[uint32]uint32{}
		for key := uint32(firstDependency); key < firstDependency+dependenciesCount; key++ {
			overrides[key] = 1
		}

		for _, expectHit := range []bool{false, true} {
			value, evaluations := h.build(ctx, t, functions, overrides, keyRoot)
			require.Equal(t, uint32(dependenciesCount), value)
			if expectHit {
				require.Zero(t, evaluations[keyRoot])
			} else {
				require.NotZero(t, evaluations[keyRoot])
			}
		}
	})

	// Key whose set of dependencies depends on the value of A.
	varyingFunctions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){
		keyRoot: func(get func(uint32) (uint32, bool)) (uint32, bool) {
			a, ok := get(keyA)
			if !ok {
				return 0, false
			}
			if a == 0 {
				return get(keyB)
			}
			return get(keyC)
		},
	}

	t.Run("VaryingDependencies", func(t *testing.T) {
		// Cache entries need to be merged, so that keys whose
		// dependencies vary between evaluations can still be
		// obtained from the cache.
		h := newCacheTestHarness(t)
		for i, step := range []struct {
			a, b, c, value uint32
			expectHit      bool
		}{
			// Initial evaluation depends on {A, B}.
			{a: 0, b: 5, c: 7, value: 5, expectHit: false},
			// Evaluation depending on {A, C}. This reduces
			// the initial lookup result to {A}, causing
			// the previous evaluation to be unreachable.
			{a: 1, b: 5, c: 7, value: 7, expectHit: false},
			{a: 0, b: 5, c: 7, value: 5, expectHit: false},
			// Both variants are now present in the cache.
			{a: 1, b: 5, c: 7, value: 7, expectHit: true},
			{a: 0, b: 5, c: 7, value: 5, expectHit: true},
			// Changing the value of B only affects the
			// variant that depends on it.
			{a: 0, b: 6, c: 7, value: 6, expectHit: false},
			{a: 1, b: 6, c: 7, value: 7, expectHit: true},
			{a: 0, b: 6, c: 7, value: 6, expectHit: true},
			{a: 0, b: 5, c: 7, value: 5, expectHit: true},
		} {
			value, evaluations := h.build(ctx, t, varyingFunctions, map[uint32]uint32{keyA: step.a, keyB: step.b, keyC: step.c}, keyRoot)
			require.Equal(t, step.value, value, "step %d", i)
			if step.expectHit {
				require.Zero(t, evaluations[keyRoot], "step %d", i)
			} else {
				require.NotZero(t, evaluations[keyRoot], "step %d", i)
			}
		}
	})

	t.Run("NestedVaryingDependencies", func(t *testing.T) {
		// Variants that only start to differ after multiple
		// lookups. Lookup results returning missing
		// dependencies need to be reduced to the dependencies
		// that are shared by all variants passing through them.
		const keyD = 4
		functions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){
			keyRoot: func(get func(uint32) (uint32, bool)) (uint32, bool) {
				a, ok := get(keyA)
				if !ok {
					return 0, false
				}
				if a != 0 {
					return 100, true
				}
				b, ok := get(keyB)
				if !ok {
					return 0, false
				}
				if b == 0 {
					return get(keyC)
				}
				return get(keyD)
			},
		}

		h := newCacheTestHarness(t)
		for i, step := range []struct {
			a, b, value uint32
			expectHit   bool
		}{
			// Depends on {A}.
			{a: 1, b: 0, value: 100, expectHit: false},
			// Depends on {A, B, C}.
			{a: 0, b: 0, value: 30, expectHit: false},
			// Depends on {A, B, D}. The lookup result
			// returning {B, C} is reduced to {B}.
			{a: 0, b: 1, value: 40, expectHit: false},
			// The variant depending on {A, B, C} needs
			// to be re-evaluated, as the lookup result
			// returning {C} is not present yet.
			{a: 0, b: 0, value: 30, expectHit: false},
			// All variants are now present.
			{a: 0, b: 1, value: 40, expectHit: true},
			{a: 0, b: 0, value: 30, expectHit: true},
			{a: 1, b: 0, value: 100, expectHit: true},
		} {
			value, evaluations := h.build(ctx, t, functions, map[uint32]uint32{keyA: step.a, keyB: step.b, keyC: 30, keyD: 40}, keyRoot)
			require.Equal(t, step.value, value, "step %d", i)
			if step.expectHit {
				require.Zero(t, evaluations[keyRoot], "step %d", i)
			} else {
				require.NotZero(t, evaluations[keyRoot], "step %d", i)
			}
		}
	})

	t.Run("IndirectionCollapse", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			elapsed        time.Duration
			expectFinalHit bool
		}{
			// Lookup results containing indirection that
			// were created recently are merged.
			{name: "Recent", elapsed: cacheTestIndirectionMaximumAge / 2, expectFinalHit: true},
			// Lookup results containing indirection that
			// were created a long time ago are overwritten,
			// causing other variants to be discarded.
			{name: "Expired", elapsed: cacheTestIndirectionMaximumAge * 2, expectFinalHit: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newCacheTestHarness(t)
				_, evaluations := h.build(ctx, t, varyingFunctions, map[uint32]uint32{keyA: 0, keyB: 5, keyC: 7}, keyRoot)
				require.NotZero(t, evaluations[keyRoot])
				_, evaluations = h.build(ctx, t, varyingFunctions, map[uint32]uint32{keyA: 1, keyB: 5, keyC: 7}, keyRoot)
				require.NotZero(t, evaluations[keyRoot])
				_, evaluations = h.build(ctx, t, varyingFunctions, map[uint32]uint32{keyA: 1, keyB: 5, keyC: 7}, keyRoot)
				require.Zero(t, evaluations[keyRoot])

				h.clock.now = h.clock.now.Add(tc.elapsed)
				_, evaluations = h.build(ctx, t, varyingFunctions, map[uint32]uint32{keyA: 0, keyB: 5, keyC: 7}, keyRoot)
				require.NotZero(t, evaluations[keyRoot])

				value, evaluations := h.build(ctx, t, varyingFunctions, map[uint32]uint32{keyA: 1, keyB: 5, keyC: 7}, keyRoot)
				require.Equal(t, uint32(7), value)
				if tc.expectFinalHit {
					require.Zero(t, evaluations[keyRoot])
				} else {
					require.NotZero(t, evaluations[keyRoot])
				}
			})
		}
	})

	t.Run("ValueFallback", func(t *testing.T) {
		// Let the root key depend on a key M and an override
		// Y. M in turn depends on an override X. If M's key
		// reference is lower than the root's, M is stored
		// inside the root's graphlet. This means that the
		// graphlet depends on {X, Y}, while the value depends
		// on {M, Y}.
		const keyX, keyY = 1, 2
		keyM, keyR := uint32(10), uint32(11)
		if bytes.Compare(cacheTestKeyReference(keyM).GetRawReference(), cacheTestKeyReference(keyR).GetRawReference()) > 0 {
			keyM, keyR = keyR, keyM
		}

		functions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){
			keyM: func(get func(uint32) (uint32, bool)) (uint32, bool) {
				x, ok := get(keyX)
				return x / 10, ok
			},
			keyR: func(get func(uint32) (uint32, bool)) (uint32, bool) {
				m, okM := get(keyM)
				y, okY := get(keyY)
				return m + y, okM && okY
			},
		}

		h := newCacheTestHarness(t)
		value, evaluations := h.build(ctx, t, functions, map[uint32]uint32{keyX: 1, keyY: 4}, keyR)
		require.Equal(t, uint32(4), value)
		require.NotZero(t, evaluations[keyM])
		require.NotZero(t, evaluations[keyR])

		// Changing X causes the graphlet lookup to fail.
		// However, M yields the same value as before, meaning
		// that the value of the root can be obtained from the
		// cache.
		value, evaluations = h.build(ctx, t, functions, map[uint32]uint32{keyX: 2, keyY: 4}, keyR)
		require.Equal(t, uint32(4), value)
		require.NotZero(t, evaluations[keyM])
		require.Zero(t, evaluations[keyR])

		// The previous build should have uploaded the graphlet
		// corresponding to the new value of X, so that M no
		// longer needs to be evaluated.
		value, evaluations = h.build(ctx, t, functions, map[uint32]uint32{keyX: 2, keyY: 4}, keyR)
		require.Equal(t, uint32(4), value)
		require.Zero(t, evaluations[keyM])
		require.Zero(t, evaluations[keyR])

		// Changing Y invalidates both the graphlet and value.
		value, evaluations = h.build(ctx, t, functions, map[uint32]uint32{keyX: 2, keyY: 5}, keyR)
		require.Equal(t, uint32(5), value)
		require.NotZero(t, evaluations[keyR])
	})
}

// cacheLookupTestQueues places keys whose value is being looked up in
// the cache in a separate queue. The probe keys that are used by
// cacheTestHarness have their own queue, as they are never cached.
// Workers for the queue of the remaining keys are only launched if
// requested, so that tests can assert that cache hits are obtained
// without evaluating any keys.
type cacheLookupTestQueues struct {
	probeQueue       *model_evaluation.RecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata]
	cacheLookupQueue *model_evaluation.RecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata]
	evaluationQueue  *model_evaluation.RecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata]
	evaluate         bool
}

func newCacheLookupTestQueues(evaluate bool) *cacheLookupTestQueues {
	return &cacheLookupTestQueues{
		probeQueue:       model_evaluation.NewRecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata](),
		cacheLookupQueue: model_evaluation.NewRecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata](),
		evaluationQueue:  model_evaluation.NewRecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata](),
		evaluate:         evaluate,
	}
}

func (q *cacheLookupTestQueues) PickQueue(keyFormat model_format.Format, isCacheLookup bool) *model_evaluation.RecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata] {
	if isCacheLookup {
		return q.cacheLookupQueue
	}
	if keyFormat.View().GetProto().String() == "google.protobuf.StringValue" {
		return q.probeQueue
	}
	return q.evaluationQueue
}

func (q *cacheLookupTestQueues) ProcessAllEvaluatableKeys(group program.Group, computer *model_evaluation.RecursiveComputer[object.LocalReference, model_core.ReferenceMetadata]) {
	queues := []*model_evaluation.RecursiveComputerEvaluationQueue[object.LocalReference, model_core.ReferenceMetadata]{q.probeQueue, q.cacheLookupQueue}
	if q.evaluate {
		queues = append(queues, q.evaluationQueue)
	}
	for _, queue := range queues {
		group.Go(func(ctx context.Context, siblingsGroup, group program.Group) error {
			for computer.ProcessNextEvaluatableKey(ctx, queue) {
			}
			return nil
		})
	}
}

func TestRecursiveComputerCacheLookupQueue(t *testing.T) {
	// Cache lookups should be processed by the cache lookup queue,
	// so that they don't occupy the queue that is used to evaluate
	// keys. Only keys for which the lookup yields a miss should be
	// moved to the evaluation queue.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const keyA, keyB, keyRoot = 1, 2, 100
	functions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){
		keyB: func(get func(uint32) (uint32, bool)) (uint32, bool) {
			a, ok := get(keyA)
			return a * 2, ok
		},
		keyRoot: func(get func(uint32) (uint32, bool)) (uint32, bool) {
			b, ok := get(keyB)
			return b + 1, ok
		},
	}
	h := newCacheTestHarness(t)

	// Populate the cache.
	h.queues = newCacheLookupTestQueues(true)
	value, evaluations := h.build(ctx, t, functions, map[uint32]uint32{keyA: 5}, keyRoot)
	require.Equal(t, uint32(11), value)
	require.NotZero(t, evaluations[keyB])
	require.NotZero(t, evaluations[keyRoot])

	// Rebuilding should yield cache hits for all keys. As nothing
	// needs to be evaluated, the build must complete without any
	// workers for the evaluation queue.
	h.queues = newCacheLookupTestQueues(false)
	value, evaluations = h.build(ctx, t, functions, map[uint32]uint32{keyA: 5}, keyRoot)
	require.Equal(t, uint32(11), value)
	require.Zero(t, evaluations[keyB])
	require.Zero(t, evaluations[keyRoot])

	// Changing the value of A causes misses, meaning that keys
	// are moved to the evaluation queue.
	h.queues = newCacheLookupTestQueues(true)
	value, evaluations = h.build(ctx, t, functions, map[uint32]uint32{keyA: 6}, keyRoot)
	require.Equal(t, uint32(13), value)
	require.NotZero(t, evaluations[keyB])
	require.NotZero(t, evaluations[keyRoot])
}

func TestRecursiveComputerCacheLargeHoistedClosure(t *testing.T) {
	// Key D depends on key T, which adds up keys F1 to Fn. Each Fi
	// doubles the value of overridden key i. Key references are
	// picked such that D may nest T, and T hoists F1 to Fn. As
	// overridden keys are lookup keys, they are always hoisted, and
	// are not part of the hoisted closure of T.
	ctx := context.Background()
	rawReference := func(n uint32) []byte {
		return cacheTestKeyReference(n).GetRawReference()
	}

	// isHoisted returns whether T is hoisted by D, meaning that it
	// is part of the evaluations of D at the top level, as opposed
	// to being nested into the graphlet of D. It also checks that a
	// subsequent build picks up a change to one of the inputs.
	isHoisted := func(t *testing.T, inputs uint32) bool {
		hoistsAllInputs := func(keyT uint32) bool {
			for i := uint32(1); i <= inputs; i++ {
				if bytes.Compare(rawReference(keyT), rawReference(100+i)) >= 0 {
					return false
				}
			}
			return true
		}
		keyT := uint32(1000)
		for !hoistsAllInputs(keyT) {
			keyT++
		}
		keyD := keyT + 1
		for bytes.Compare(rawReference(keyD), rawReference(keyT)) <= 0 {
			keyD++
		}
		functions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){
			keyT: func(get func(uint32) (uint32, bool)) (uint32, bool) {
				total, allOK := uint32(0), true
				for i := uint32(1); i <= inputs; i++ {
					v, ok := get(100 + i)
					total += v
					allOK = allOK && ok
				}
				return total, allOK
			},
			keyD: func(get func(uint32) (uint32, bool)) (uint32, bool) {
				v, ok := get(keyT)
				return 2 * v, ok
			},
		}
		overrides := map[uint32]uint32{}
		for i := uint32(1); i <= inputs; i++ {
			functions[100+i] = func(get func(uint32) (uint32, bool)) (uint32, bool) {
				v, ok := get(i)
				return 2 * v, ok
			}
			overrides[i] = i
		}

		h := newCacheTestHarness(t)
		var topLevelKeys [][]byte
		h.inspect = func(recursiveComputer *model_evaluation.RecursiveComputer[object.LocalReference, model_core.ReferenceMetadata]) {
			ksD, err := recursiveComputer.GetOrCreateKeyState(cacheTestKey(keyD))
			require.NoError(t, err)
			evaluations, err := recursiveComputer.GetEvaluations(ctx, []*model_evaluation.KeyState[object.LocalReference, model_core.ReferenceMetadata]{ksD})
			require.NoError(t, err)
			for _, node := range evaluations.Message {
				topLevelKeys = append(topLevelKeys, node.Summary)
			}
			evaluations.Discard()
		}
		value, _ := h.build(ctx, t, functions, overrides, keyD)
		require.Equal(t, 2*inputs*(inputs+1), value)
		require.Contains(t, topLevelKeys, rawReference(keyD))

		// Incrementing input 1 increases F1 and T by 2, and D
		// by 4. Only the keys depending on input 1 should be
		// recomputed.
		h.inspect = nil
		overrides[1]++
		value, evaluations := h.build(ctx, t, functions, overrides, keyD)
		require.Equal(t, 2*inputs*(inputs+1)+4, value)
		require.Equal(t, map[uint32]int{101: 1, keyT: 1, keyD: 1}, evaluations)

		return slices.ContainsFunc(topLevelKeys, func(k []byte) bool {
			return bytes.Equal(k, rawReference(keyT))
		})
	}

	t.Run("SmallClosure", func(t *testing.T) {
		// T is nested into the graphlet of D, together with F1
		// to Fn.
		require.False(t, isHoisted(t, model_evaluation.MaximumNestedHoistedClosureSize-1))
	})

	t.Run("LargeClosure", func(t *testing.T) {
		// Nesting T would copy F1 to Fn into the graphlet of
		// D. T is hoisted instead.
		require.True(t, isHoisted(t, model_evaluation.MaximumNestedHoistedClosureSize))
	})
}

func TestRecursiveComputerConcurrentUploadAndGetEvaluations(t *testing.T) {
	// Uploading keys having variable dependencies and requesting
	// their evaluations both cause graphlets to be computed, which
	// replaces the value states of the keys and their dependencies.
	// Run these concurrently, so that the race detector can catch
	// any unsynchronized access to value states. As the exact
	// interleaving is not deterministic, this test is not
	// guaranteed to catch all races.
	ctx := context.Background()
	h := newCacheTestHarness(t)

	// Keys 1 to 10 are overridden, making them variable
	// dependencies. Keys 100 to 199 form a chain, where each key
	// also depends on one of the overridden keys. This causes
	// dependencies to be nested into graphlets.
	const overriddenKeys, firstChainKey, chainLength = 10, 100, 100
	functions := map[uint32]func(get func(uint32) (uint32, bool)) (uint32, bool){}
	for i := uint32(0); i < chainLength; i++ {
		key := firstChainKey + i
		functions[key] = func(get func(uint32) (uint32, bool)) (uint32, bool) {
			v, ok := get(key%overriddenKeys + 1)
			if key > firstChainKey {
				previous, okPrevious := get(key - 1)
				v += previous
				ok = ok && okPrevious
			}
			return v, ok
		}
	}
	lastKey := uint32(firstChainKey + chainLength - 1)
	computer := &cacheTestComputer{
		functions:   functions,
		root:        lastKey,
		evaluations: map[uint32]int{},
	}
	queues := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](4).NewQueues()
	recursiveComputer := model_evaluation.NewRecursiveComputer(
		computer,
		queues,
		object.SHA256V1ReferenceFormat,
		testChunkingParameters,
		h.storage,
		h.storage,
		/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("9aa6b4ec3b3a1b6c3c4d7b0b07dcb1f3ee5e2e2a59a4b2e5e1f4e0de8d0e5c1a", 100, 0, 0, 0),
		h.graphletReader,
		h.lookupResultReader,
		h.lookupResultInitialReader,
		h.keysReader,
		h.cacheDeterministicEncoder,
		h.cacheKeyedEncoder,
		h.clock,
		cacheTestIndirectionMaximumAge,
	)
	for key := uint32(1); key <= overriddenKeys; key++ {
		require.NoError(t, recursiveComputer.OverrideKeyState(cacheTestKeyReference(key), cacheTestValue(key)))
	}

	probeKeyState, err := recursiveComputer.GetOrCreateKeyState(
		util.Must(
			marshalTestTopLevelAny(
				model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
					&wrapperspb.StringValue{Value: "probe"},
				),
			),
		),
	)
	require.NoError(t, err)
	require.NoError(t, program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
		queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
		return recursiveComputer.WaitForEvaluation(ctx, probeKeyState)
	}))

	var chainKeyStates []*model_evaluation.KeyState[object.LocalReference, model_core.ReferenceMetadata]
	for i := uint32(0); i < chainLength; i++ {
		ks, err := recursiveComputer.GetOrCreateKeyState(cacheTestKey(firstChainKey + i))
		require.NoError(t, err)
		chainKeyStates = append(chainKeyStates, ks)
	}

	// Upload all keys, while concurrently requesting evaluations
	// until uploading completes.
	recursiveComputer.GracefullyStopUploading()
	var wg sync.WaitGroup
	var uploadingDone atomic.Bool
	errs := make(chan error, 9)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer uploadingDone.Store(true)
		for {
			shouldContinue, err := recursiveComputer.ProcessNextUploadableKey(ctx)
			if err != nil {
				errs <- err
				return
			}
			if !shouldContinue {
				return
			}
		}
	}()
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := i; !uploadingDone.Load(); j = (j + 8) % len(chainKeyStates) {
				evaluations, err := recursiveComputer.GetEvaluations(ctx, chainKeyStates[j:j+1])
				if err != nil {
					errs <- err
					return
				}
				evaluations.Discard()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	// Requesting evaluations after uploading should still work.
	evaluations, err := recursiveComputer.GetEvaluations(ctx, chainKeyStates)
	require.NoError(t, err)
	require.NotEmpty(t, evaluations.Message)
	evaluations.Discard()
}
