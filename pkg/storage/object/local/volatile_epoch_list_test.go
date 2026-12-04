package local_test

import (
	"testing"
	"time"

	"bonanza.build/pkg/storage/object/local"

	"github.com/buildbarn/bb-storage/pkg/random"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestVolatileEpochListWatermarkLookahead(t *testing.T) {
	t0 := time.Unix(1700000000, 0).UTC()

	// Create an epoch list, and write 10 bytes of data every
	// second for a given number of seconds.
	newEpochList := func(ctrl *gomock.Controller, maximumLocationSpan uint64, seconds int) local.EpochList {
		now := t0
		clock := NewMockClock(ctrl)
		clock.EXPECT().Now().DoAndReturn(func() time.Time { return now }).AnyTimes()
		el := local.NewVolatileEpochList(maximumLocationSpan, random.NewFastSingleThreadedGenerator(), &local.LeaseTrackingConfiguration{
			Clock:              clock,
			WatermarkLookahead: time.Minute,
		})
		for i := 1; i <= seconds; i++ {
			now = t0.Add(time.Duration(i) * time.Second)
			require.NoError(t, el.FinalizeWriteUpToLocation(uint64(10*i)))
		}
		return el
	}

	t.Run("FreeSpace", func(t *testing.T) {
		// 1200 bytes of data were written into a store that
		// can hold 10000 bytes. Even though more than half of
		// the data was written during the last minute, writing
		// at the same rate for another minute does not cause
		// any data to be overwritten. The watermark should thus
		// remain at the time the store was created, instead of
		// invalidating the leases of all objects.
		ctrl := gomock.NewController(t)
		el := newEpochList(ctrl, 10000, 120)
		require.Equal(t, t0, el.GetWatermark())
		require.Equal(t, t0, el.GetSafeSince(0))
	})

	t.Run("Full", func(t *testing.T) {
		// 6000 bytes of data were written into a store that
		// can hold 5000 bytes. The lookahead is estimated at
		// twice the 610 bytes written during the last minute,
		// meaning that data up to location 1000 + 1220 = 2220 is
		// about to be overwritten. Writing at that location
		// started 223 seconds after the store was created.
		ctrl := gomock.NewController(t)
		el := newEpochList(ctrl, 5000, 600)
		require.Equal(t, t0.Add(223*time.Second), el.GetWatermark())
	})
}
