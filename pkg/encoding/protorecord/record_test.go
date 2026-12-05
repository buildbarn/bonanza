package protorecord_test

import (
	"bytes"
	"math/rand/v2"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"

	"github.com/stretchr/testify/require"
)

// mustNewRegion places data in a new buffer, returning a region
// spanning all of it.
func mustNewRegion(b []byte) protorecord.Region {
	r, err := protorecord.NewRegion(b)
	if err != nil {
		panic(err)
	}
	return r
}

// getRecordField returns the payload of a field contained in a
// validated record, and whether the field is present.
func getRecordField(b []byte, num protorecord.FieldNumber) ([]byte, bool) {
	payload, _, ok := protorecord.GetRecordFieldWithLayout(mustNewRegion(b), num)
	return payload.Raw(), ok
}

type testField struct {
	payload []byte
	layout  protorecord.FieldLayout
}

// appendTestRecord appends a record containing a set of fields, keyed
// by field number.
func appendTestRecord(dst []byte, fields map[protorecord.FieldNumber]testField) []byte {
	var mask uint64
	var nums []protorecord.FieldNumber
	for num := protorecord.FieldNumber(1); num <= protorecord.MaximumRecordFieldNumber; num++ {
		if _, ok := fields[num]; ok {
			mask |= protorecord.RecordFieldBit(num)
			nums = append(nums, num)
		}
	}
	sizes := make([]int, 0, len(nums))
	layouts := make([]protorecord.FieldLayout, 0, len(nums))
	for _, num := range nums {
		sizes = append(sizes, len(fields[num].payload))
		layouts = append(layouts, fields[num].layout)
	}
	return protorecord.AppendRecord(dst, mask, sizes, layouts, func(dst []byte, i int) []byte {
		return append(dst, fields[nums[i]].payload...)
	})
}

func TestRecord(t *testing.T) {
	t.Run("Empty", func(t *testing.T) {
		require.Empty(t, appendTestRecord(nil, nil))
		require.Equal(t, uint32(0), protorecord.ComputeRecordSizeBytes(0, 0))

		_, err := protorecord.ParseRecord(mustNewRegion(nil))
		require.NoError(t, err)
		_, ok := getRecordField(nil, 1)
		require.False(t, ok)
	})

	t.Run("SingleField", func(t *testing.T) {
		// A record with a single field carries no sizes: it is
		// only prefixed with its presence mask. Field 3 is
		// stored in bit 4, as bits 0 and 1 hold a field layout.
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{3: {payload: []byte("abc")}})
		require.Equal(t, []byte{0x10, 'a', 'b', 'c'}, data)

		payload, ok := getRecordField(data, 3)
		require.True(t, ok)
		require.Equal(t, []byte("abc"), payload)
		_, ok = getRecordField(data, 2)
		require.False(t, ok)
		require.False(t, protorecord.RecordHasLinks(mustNewRegion(data)))
	})

	t.Run("PresentButEmpty", func(t *testing.T) {
		// A field that is present with an empty payload must
		// be distinguishable from an absent field.
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{1: {payload: []byte{}}, 2: {payload: []byte("x")}})
		require.Equal(t, []byte{0x0c, 0x00, 'x'}, data)

		payload, ok := getRecordField(data, 1)
		require.True(t, ok)
		require.NotNil(t, payload)
		require.Empty(t, payload)
	})

	t.Run("FieldLayouts", func(t *testing.T) {
		// The layout of the first field is stored in the presence
		// mask, and the layouts of the other fields are stored in
		// the lowest two bits of their sizes.
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			1: {payload: []byte{0x01, 0x00, 0x00, 0x00}, layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
			2: {payload: []byte("x")},
			3: {payload: protorecord.AppendPackedLinks(nil, []uint32{2, 3}), layout: protorecord.FieldLayoutPackedScalarsOrLinks},
		})
		require.Equal(t, []byte{
			0x1d, 0x10, 0x17,
			0x01, 0x00, 0x00, 0x00,
			'x',
			0x00, 0x02, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00,
		}, data)
		require.True(t, protorecord.RecordHasLinks(mustNewRegion(data)))

		r, err := protorecord.ParseRecord(mustNewRegion(data))
		require.NoError(t, err)
		var layouts []protorecord.FieldLayout
		for _, field := range r.Fields() {
			layouts = append(layouts, field.Layout)
		}
		require.Equal(t, []protorecord.FieldLayout{protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.FieldLayoutValueWithoutLinks, protorecord.FieldLayoutPackedScalarsOrLinks}, layouts)

		// Links can be located without a schema.
		require.Equal(t, []protorecord.LinkSlot{
			{Offset: 3, Index: 1},
			{Offset: 9, Index: 2},
			{Offset: 13, Index: 3},
		}, protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0))
		require.NoError(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize))
	})

	t.Run("Which", func(t *testing.T) {
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{2: {}, 30: {payload: []byte("macro")}})
		members := protorecord.RecordFieldMask(29, 30)
		require.Equal(t, protorecord.FieldNumber(30), protorecord.WhichRecordField(mustNewRegion(data), members))
		require.Equal(t, protorecord.FieldNumber(0), protorecord.WhichRecordField(mustNewRegion(data), protorecord.RecordFieldBit(3)))

		r, err := protorecord.ParseRecord(mustNewRegion(data))
		require.NoError(t, err)
		require.NoError(t, r.CheckOneof(members))
		require.Error(t, r.CheckOneof(protorecord.RecordFieldMask(2, 30)))
	})

	t.Run("RoundTrip", func(t *testing.T) {
		// Random records, including ones with payloads large
		// enough to require wider sizes.
		random := rand.New(rand.NewPCG(1, 2))
		for range 1000 {
			fields := map[protorecord.FieldNumber]testField{}
			for num := protorecord.FieldNumber(1); num <= protorecord.MaximumRecordFieldNumber; num++ {
				if random.IntN(8) == 0 {
					fields[num] = testField{
						payload: bytes.Repeat([]byte{byte(num)}, random.IntN(1<<random.IntN(17))),
						layout:  protorecord.FieldLayout(random.IntN(4)),
					}
				}
			}
			data := appendTestRecord(nil, fields)

			r, err := protorecord.ParseRecord(mustNewRegion(data))
			require.NoError(t, err)
			seen := 0
			for num, field := range r.Fields() {
				require.Equal(t, fields[num].payload, field.Region.Raw())
				require.Equal(t, fields[num].layout, field.Layout)
				seen++
			}
			require.Equal(t, len(fields), seen)
			for num := protorecord.FieldNumber(1); num <= protorecord.MaximumRecordFieldNumber; num++ {
				payload, ok := getRecordField(data, num)
				expected, expectedOK := fields[num]
				require.Equal(t, expectedOK, ok)
				require.Equal(t, expected.payload, payload)
			}
		}
	})

	t.Run("Invalid", func(t *testing.T) {
		for name, data := range map[string][]byte{
			"MaskZero":         {0x00},
			"MaskNotMinimal":   {0x84, 0x00, 'x'},
			"MaskTruncated":    {0x84},
			"KindWithoutField": {0x01},
			// Fields 1 and 2 are present, but the header
			// lacks room for the size of the second field.
			"TooFewBytesForSizes": {0x0c},
			"Decreasing":          {0x1c, 0x08, 0x04, 'a', 'b'},
			"OutOfBounds":         {0x0c, 0x0c, 'a', 'b'},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := protorecord.ParseRecord(mustNewRegion(data))
				require.Error(t, err)
			})
		}
	})
}

func TestLinks(t *testing.T) {
	link := func(index byte) []byte {
		return []byte{index, 0x00, 0x00, 0x00}
	}
	// A record containing a link, used as an element of a list.
	element := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
		1: {payload: []byte("name")},
		2: {payload: link(2), layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
	})
	elementWithOnlyLink := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
		2: {payload: link(3), layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
	})
	elementWithoutLinks := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
		1: {payload: []byte("abc")},
	})
	elements := [][]byte{element, elementWithOnlyLink, elementWithoutLinks}
	list := protorecord.AppendList(
		nil,
		[]int{len(element), len(elementWithOnlyLink), len(elementWithoutLinks)},
		func(i int) bool { return i < 2 },
		func(dst []byte, i int) []byte { return append(dst, elements[i]...) },
	)
	data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
		1: {payload: link(1), layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
		// An unknown field holding a list.
		7: {payload: list, layout: protorecord.FieldLayoutListOfFlaggedElements},
	})

	t.Run("Walk", func(t *testing.T) {
		slots := protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0)
		var indices []int
		for _, slot := range slots {
			require.Equal(t, []byte{byte(slot.Index), 0x00, 0x00, 0x00}, data[slot.Offset:slot.Offset+4])
			indices = append(indices, slot.Index)
		}
		require.Equal(t, []int{1, 2, 3}, indices)
	})

	t.Run("Validate", func(t *testing.T) {
		require.NoError(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize))
		// Indices are zero-based, meaning an object containing
		// index 3 needs to have a degree of at least 4.
		require.NoError(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, 4))
		require.ErrorContains(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, 3), "link index 3 is out of range, as the link table only has 3 entries")
		require.NoError(t, protorecord.ValidateLinksOfLayout(mustNewRegion(link(0)), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize))
		// Payloads smaller than a link cannot contain any.
		require.Error(t, protorecord.ValidateLinksOfLayout(mustNewRegion([]byte{0x01, 0x02}), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize))
		// Elements of lists are records, meaning that lists
		// can't contain links directly.
		linkList := protorecord.AppendList(
			nil,
			[]int{len(element), 4},
			func(int) bool { return true },
			func(dst []byte, i int) []byte { return append(dst, [][]byte{element, link(3)}[i]...) },
		)
		require.Error(t, protorecord.ValidateLinksOfLayout(mustNewRegion(linkList), protorecord.FieldLayoutListOfFlaggedElements, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize))
	})

	t.Run("MarkedWithoutLinks", func(t *testing.T) {
		// Payloads that are marked as containing links must
		// actually contain at least one. Otherwise it would not
		// be possible to determine whether a message contains
		// links without knowing its schema.
		const errRecordWithoutLinks = "record is marked as containing links, but none of its fields are"
		// Payloads of exactly 4 bytes are links, so use a
		// record that is larger.
		recordWithoutLinks := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			1: {payload: []byte("abcdef")},
		})
		require.ErrorContains(t, protorecord.ValidateLinksOfLayout(mustNewRegion(recordWithoutLinks), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize), errRecordWithoutLinks)

		// The same applies to records nested in fields and
		// elements of lists.
		nested := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			1: {payload: link(0), layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
			2: {payload: recordWithoutLinks, layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
		})
		require.ErrorContains(t, protorecord.ValidateLinksOfLayout(mustNewRegion(nested), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize), errRecordWithoutLinks)
		flaggedList := protorecord.AppendList(
			nil,
			[]int{len(element), len(recordWithoutLinks)},
			func(int) bool { return true },
			func(dst []byte, i int) []byte { return append(dst, [][]byte{element, recordWithoutLinks}[i]...) },
		)
		require.ErrorContains(t, protorecord.ValidateLinksOfLayout(mustNewRegion(flaggedList), protorecord.FieldLayoutListOfFlaggedElements, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize), errRecordWithoutLinks)
	})
}

// appendLargeTestRecord appends a record containing a set of fields,
// keyed by field number. Unlike appendTestRecord, it does not rely on
// AppendRecord(), meaning that it supports field numbers above
// protorecord.MaximumRecordFieldNumber.
func appendLargeTestRecord(dst []byte, nums []protorecord.FieldNumber, fields map[protorecord.FieldNumber]testField) []byte {
	maskBits := protorecord.AppendReferencePresenceMask(nil, nums, fields[nums[0]].layout)

	// Determine the width of the cumulative sizes.
	payloadsSizeBytes := 0
	for _, num := range nums {
		payloadsSizeBytes += len(fields[num].payload)
	}
	w := 1
	for len(maskBits)+(len(nums)-1)*w+payloadsSizeBytes >= 1<<(8*w-2) {
		w++
	}

	dst = append(dst, maskBits...)
	offset := 0
	for i, num := range nums[1:] {
		offset += len(fields[nums[i]].payload)
		value := offset<<2 | int(fields[num].layout)
		for j := range w {
			dst = append(dst, byte(value>>(8*j)))
		}
	}
	for _, num := range nums {
		dst = append(dst, fields[num].payload...)
	}
	return dst
}

func TestWorstCaseMessageFieldSize(t *testing.T) {
	t.Run("Examples", func(t *testing.T) {
		// Fields 1 to 5 lie in the first token of the presence
		// mask, which is always a group.
		require.Equal(t, 1+1+10, protorecord.WorstCaseMessageFieldSizeBytes(20, 5, 10))
		require.Equal(t, 2+1+10, protorecord.WorstCaseMessageFieldSizeBytes(20, 6, 10))
		require.Equal(t, 2+2+10, protorecord.WorstCaseMessageFieldSizeBytes(1<<6, 62, 10))
		require.Equal(t, 2+3+10, protorecord.WorstCaseMessageFieldSizeBytes(1<<14, 62, 10))
	})

	t.Run("Subsets", func(t *testing.T) {
		// For random records, the sum of the worst-case sizes of
		// the fields of any subset of their fields should be an
		// upper bound of the size of a record containing them.
		random := rand.New(rand.NewPCG(1, 2))
		for range 10000 {
			var mask uint64
			payloadSizes := map[protorecord.FieldNumber]int{}
			for num := protorecord.FieldNumber(1); num <= protorecord.MaximumRecordFieldNumber; num++ {
				if random.IntN(4) == 0 {
					mask |= protorecord.RecordFieldBit(num)
					payloadSizes[num] = random.IntN(1 << random.IntN(17))
				}
			}
			totalPayloadsSizeBytes := 0
			for _, size := range payloadSizes {
				totalPayloadsSizeBytes += size
			}
			messageSizeBytes := int(protorecord.ComputeRecordSizeBytes(mask, uint64(totalPayloadsSizeBytes)))

			for range 10 {
				var subsetMask uint64
				subsetPayloadsSizeBytes := 0
				worstCaseSizeBytes := 0
				for num, size := range payloadSizes {
					if random.IntN(2) == 0 {
						subsetMask |= protorecord.RecordFieldBit(num)
						subsetPayloadsSizeBytes += size
						worstCaseSizeBytes += protorecord.WorstCaseMessageFieldSizeBytes(messageSizeBytes, num, size)
					}
				}
				require.LessOrEqual(t, int(protorecord.ComputeRecordSizeBytes(subsetMask, uint64(subsetPayloadsSizeBytes))), worstCaseSizeBytes)
			}
		}
	})
}

func TestRecordLargeFieldNumbers(t *testing.T) {
	// Records may contain fields whose numbers exceed the maximum
	// supported by generated code. These need to be parsed
	// correctly, so that the limit can be raised in the future
	// without causing existing implementations to reject records.
	nums := []protorecord.FieldNumber{3, 62, 63, 100, 1000}
	fields := map[protorecord.FieldNumber]testField{
		3:    {payload: []byte("abc")},
		62:   {payload: []byte("x")},
		63:   {payload: []byte("yz")},
		100:  {payload: []byte{5, 0, 0, 0}, layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
		1000: {payload: []byte("hello")},
	}
	data := appendLargeTestRecord(nil, nums, fields)
	// Fields whose numbers exceed the maximum are reported as
	// having number 0.
	reportedNums := []protorecord.FieldNumber{3, 62, 0, 0, 0}

	t.Run("Parse", func(t *testing.T) {
		_, err := protorecord.ParseRecord(mustNewRegion(data))
		require.NoError(t, err)
	})

	t.Run("KnownFields", func(t *testing.T) {
		// Fields with low numbers can be accessed as usual.
		payload, ok := getRecordField(data, 3)
		require.True(t, ok)
		require.Equal(t, []byte("abc"), payload)

		payload, ok = getRecordField(data, 62)
		require.True(t, ok)
		require.Equal(t, []byte("x"), payload)

		_, ok = getRecordField(data, 4)
		require.False(t, ok)
		require.True(t, protorecord.HasRecordField(mustNewRegion(data), 62))
		require.False(t, protorecord.HasRecordField(mustNewRegion(data), 61))
	})

	t.Run("FieldNumbers", func(t *testing.T) {
		var actual []protorecord.FieldNumber
		for num := range protorecord.RecordFieldNumbers(mustNewRegion(data)) {
			actual = append(actual, num)
		}
		require.Equal(t, reportedNums, actual)
	})

	t.Run("Fields", func(t *testing.T) {
		r, err := protorecord.ParseRecord(mustNewRegion(data))
		require.NoError(t, err)
		var actualNums []protorecord.FieldNumber
		for num, field := range r.Fields() {
			expected := fields[nums[len(actualNums)]]
			actualNums = append(actualNums, num)
			require.Equal(t, expected.payload, field.Region.Raw(), "field %d", num)
			require.Equal(t, expected.layout, field.Layout, "field %d", num)
		}
		require.Equal(t, reportedNums, actualNums)
	})

	t.Run("ForEachRecordField", func(t *testing.T) {
		var actualNums []protorecord.FieldNumber
		protorecord.ForEachRecordField(mustNewRegion(data), 10, func(num protorecord.FieldNumber, payload protorecord.Region, payloadOffset int, layout protorecord.FieldLayout) {
			expected := fields[nums[len(actualNums)]]
			actualNums = append(actualNums, num)
			require.Equal(t, expected.payload, payload.Raw(), "field %d", num)
			require.Equal(t, payload.Raw(), data[payloadOffset-10:payloadOffset-10+len(payload.Raw())], "field %d", num)
		})
		require.Equal(t, reportedNums, actualNums)
	})

	t.Run("Links", func(t *testing.T) {
		// Links contained in fields with high numbers must be
		// located and validated.
		slots := protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0)
		require.Len(t, slots, 1)
		require.Equal(t, 5, slots[0].Index)
		require.Equal(t, []byte{5, 0, 0, 0}, data[slots[0].Offset:slots[0].Offset+4])
		require.True(t, protorecord.RecordHasLinks(mustNewRegion(data)))

		require.NoError(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, 6))
		require.ErrorContains(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.DefaultMaximumDepth, 5), "link index 5 is out of range")
	})

	t.Run("SingleHighField", func(t *testing.T) {
		// A record in which only a field with a high number is
		// present. Its field layout is stored in the lowest bits of
		// the presence mask.
		data := appendLargeTestRecord(nil, []protorecord.FieldNumber{70}, map[protorecord.FieldNumber]testField{
			70: {payload: []byte{1, 0, 0, 0}, layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
		})
		_, err := protorecord.ParseRecord(mustNewRegion(data))
		require.NoError(t, err)
		_, ok := getRecordField(data, 62)
		require.False(t, ok)
		var actual []protorecord.FieldNumber
		for num := range protorecord.RecordFieldNumbers(mustNewRegion(data)) {
			actual = append(actual, num)
		}
		require.Equal(t, []protorecord.FieldNumber{0}, actual)
		require.Len(t, protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0), 1)
	})

	t.Run("InvalidPresenceMask", func(t *testing.T) {
		// The integers stored in skips must be encoded using
		// the fewest bytes possible.
		_, err := protorecord.ParseRecord(mustNewRegion([]byte{0x84, 0x80, 0x85, 0x00, 0x01}))
		require.EqualError(t, err, "presence mask is not encoded using the fewest bytes possible")

		_, err = protorecord.ParseRecord(mustNewRegion(bytes.Repeat([]byte{0x84}, 12)))
		require.EqualError(t, err, "presence mask is truncated")
	})
}
