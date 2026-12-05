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

	// Write 10 bytes per second for the given number of seconds.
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
		// 1200 of 10000 bytes used. The lookahead fits in the
		// free space, so nothing is about to be overwritten.
		ctrl := gomock.NewController(t)
		el := newEpochList(ctrl, 10000, 120)
		require.Equal(t, t0, el.GetWatermark())
		require.Equal(t, t0, el.GetSafeSince(0))
	})

	t.Run("Full", func(t *testing.T) {
		// 6000 bytes written into 5000 bytes of space, with a
		// lookahead of 1220 bytes. Data up to location 2220 is
		// about to be overwritten, which was written at 223s.
		ctrl := gomock.NewController(t)
		el := newEpochList(ctrl, 5000, 600)
		require.Equal(t, t0.Add(223*time.Second), el.GetWatermark())
	})
}
