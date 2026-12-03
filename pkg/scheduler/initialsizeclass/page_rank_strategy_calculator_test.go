package initialsizeclass_test

import (
	"fmt"
	"testing"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_initialsizeclass_pb "bonanza.build/pkg/proto/model/initialsizeclass"
	"bonanza.build/pkg/scheduler/initialsizeclass"

	"github.com/stretchr/testify/require"
)

type testPageRankStrategyCalculator struct {
	calculator initialsizeclass.StrategyCalculator
}

func newTestPageRankStrategyCalculator(minimumExecutionTimeout time.Duration, acceptableExecutionTimeExponent, maximumExecutionTimeoutMultiplier, convergenceLimit float64) testPageRankStrategyCalculator {
	return testPageRankStrategyCalculator{initialsizeclass.NewPageRankStrategyCalculator(minimumExecutionTimeout, acceptableExecutionTimeExponent, maximumExecutionTimeoutMultiplier, convergenceLimit)}
}

func (sc testPageRankStrategyCalculator) GetStrategies(stats map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder, sizeClasses []uint32, timeout time.Duration) []initialsizeclass.Strategy {
	return sc.calculator.GetStrategies(sizeClassStatsFromMap(stats), sizeClasses, timeout)
}

func (sc testPageRankStrategyCalculator) GetBackgroundExecutionTimeout(stats map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder, sizeClasses []uint32, sizeClassIndex int, timeout time.Duration) time.Duration {
	return sc.calculator.GetBackgroundExecutionTimeout(sizeClassStatsFromMap(stats), sizeClasses, sizeClassIndex, timeout)
}

// sizeClassStatsFromMap converts the statistics of a set of size
// classes to the form used by StrategyCalculator.
func sizeClassStatsFromMap(stats map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder) map[uint32]*initialsizeclass.PerSizeClassStats {
	sizeClasses := make(map[uint32]*initialsizeclass.PerSizeClassStats, len(stats))
	for sizeClass, perSizeClassStats := range stats {
		v := protorecord.ToView(perSizeClassStats.Build())
		sizeClasses[sizeClass] = &initialsizeclass.PerSizeClassStats{
			PreviousExecutions:         v.GetPreviousExecutions().ToSlice(),
			InitialPageRankProbability: v.GetInitialPageRankProbability(),
		}
	}
	return sizeClasses
}

// If only a single size class is available, there is no need to make
// any choices. We should always run on that size class.
func TestPageRankStrategyCalculatorSingleSizeClass(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 0.5, 1.5, 0.001)
	require.Empty(t, strategyCalculator.GetStrategies(map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{}, []uint32{8}, 15*time.Minute))
}

// requireEqualStrategies compares two lists of Strategy objects for
// equality. Probabilities are compared with an error margin of 0.5%.
func requireEqualStrategies(t *testing.T, expected, actual []initialsizeclass.Strategy) {
	require.Len(t, actual, len(expected))
	for i := range actual {
		require.InDelta(t, expected[i].Probability, actual[i].Probability, 0.005, fmt.Sprintf("Index %d", i))
		expectedStrategy := expected[i]
		expectedStrategy.Probability = 0
		actualStrategy := actual[i]
		actualStrategy.Probability = 0
		require.Equal(t, expectedStrategy, actualStrategy, fmt.Sprintf("Index %d", i))
	}
}

// The first time an action is executed, all of the smaller size classes
// should have an equal probability of running the action.
func TestPageRankStrategyCalculatorEmpty(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 0.5, 1.5, 0.001)
	strategies := strategyCalculator.GetStrategies(map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{
		1: {},
		2: {},
		4: {},
		8: {},
	}, []uint32{1, 2, 4, 8}, 15*time.Minute)
	requireEqualStrategies(
		t,
		[]initialsizeclass.Strategy{
			{
				Probability:     1.0,
				RunInBackground: true,
			},
		},
		strategies,
	)
}

// If the action has succeeded once on both the smallest and the largest
// size class, we can assume it's relatively safe to run the action on
// all size classes. We should propose foreground execution on any size
// class. The size classes without any outcomes should have a higher
// probability, so that those also get trained.
func TestPageRankStrategyCalculatorSingleRunSuccess(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 0.5, 1.5, 0.001)
	strategies := strategyCalculator.GetStrategies(map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{
		1: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(1).Build()).Build()),
		2: {},
		4: {},
		8: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(1).Build()).Build()),
	}, []uint32{1, 2, 4, 8}, 15*time.Minute)
	requireEqualStrategies(
		t,
		[]initialsizeclass.Strategy{
			{
				Probability:                0.19,
				ForegroundExecutionTimeout: 5 * time.Second,
			},
			{
				Probability:                0.33,
				ForegroundExecutionTimeout: 5 * time.Second,
			},
			{
				Probability:                0.33,
				ForegroundExecutionTimeout: 5 * time.Second,
			},
		},
		strategies,
	)
}

// If execution succeeded on the largest and failed on the smallest, the
// smartest thing to do is to schedule a single background run against
// size class 2. The reason being that if we know that that succeeds, we
// don't need to perform any background runs to train size class 4.
func TestPageRankStrategyCalculatorSingleRunFailure(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 0.5, 1.5, 0.001)
	strategies := strategyCalculator.GetStrategies(map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{
		1: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()),
		2: {},
		4: {},
		8: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(1).Build()).Build()),
	}, []uint32{1, 2, 4, 8}, 15*time.Minute)
	requireEqualStrategies(
		t,
		[]initialsizeclass.Strategy{
			{
				RunInBackground: true,
			},
			{
				Probability:     1.0,
				RunInBackground: true,
			},
		},
		strategies,
	)
}

// When timeoutMultiplier is set to 1.5, an action with a 900s timeout
// should preferably finish within 600s. It may be the case that this
// can't even be achieved on the largest size class, as the action's
// timeout is set to a very tight value.
//
// In this case the largest size class should be the one with the
// highest probability, so that we reduce the need for doing retries.
func TestPageRankStrategyCalculatorCloseToTimeout(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 0.5, 1.5, 0.001)
	strategies := strategyCalculator.GetStrategies(map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{
		1: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(7).
					SetNanos(500000000).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()),
		2: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()),
		4: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(744).
					SetNanos(745171748).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(736).
					SetNanos(585305066).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(786).
					SetNanos(526637558).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetTimedOut((&wellknown.DurationBuilder{}).
					SetSeconds(900).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(773).
					SetNanos(860202581).Build()).Build()),
		8: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(652).
					SetNanos(236376306).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(624).
					SetNanos(11911117).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(630).
					SetNanos(320095712).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(627).
					SetNanos(102638899).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(651).
					SetNanos(795797310).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(655).
					SetNanos(97161482).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(649).
					SetNanos(54963830).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(653).
					SetNanos(183883239).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(648).
					SetNanos(783209241).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(666).
					SetNanos(485370182).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(640).
					SetNanos(917318827).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(636).
					SetNanos(910996040).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(669).
					SetNanos(358977129).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(638).
					SetNanos(876466482).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(667).
					SetNanos(615625730).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(639).
					SetNanos(109428595).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(645).
					SetNanos(421212352).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(659).
					SetNanos(724568628).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(645).
					SetNanos(199012224).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(623).
					SetNanos(819328226).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(642).
					SetNanos(84340620).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(633).
					SetNanos(645871363).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(692).
					SetNanos(204251786).Build()).Build()),
	}, []uint32{1, 2, 4, 8}, 15*time.Minute)
	requireEqualStrategies(
		t,
		[]initialsizeclass.Strategy{
			{
				Probability:     0.07,
				RunInBackground: true,
			},
			{
				Probability:     0.06,
				RunInBackground: true,
			},
			{
				Probability:     0.07,
				RunInBackground: true,
			},
		},
		strategies,
	)
}

// Size classes for which we don't have any outcomes should always
// receive a high probability. This ensures that we properly test all of
// them.
func TestPageRankStrategyCalculatorUntestedSizeClass(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 0.5, 1.5, 0.001)
	strategies := strategyCalculator.GetStrategies(map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{
		1: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(19941089).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(20017118).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(21509286).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(31062553).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(32028792).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(56637488).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(20011641).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(32338320).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(21190311).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(19520433).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(19496810).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(34248944).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(39543182).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(21466694).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(20287814).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(20572146).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(20582404).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(21701414).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(21688507).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(20296545).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(19621454).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(41513823).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(22492816).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(20089137).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(36233309).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(21063001).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(37055862).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(18909835).Build()).Build()),
		2: {},
		4: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(19648577).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(26058621).Build()).Build()),
		8: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetNanos(21127338).Build()).Build()),
	}, []uint32{1, 2, 4, 8}, 15*time.Minute)
	requireEqualStrategies(
		t,
		[]initialsizeclass.Strategy{
			{
				Probability:                0.14,
				ForegroundExecutionTimeout: 5 * time.Second,
			},
			{
				Probability:                0.56,
				ForegroundExecutionTimeout: 5 * time.Second,
			},
			{
				Probability:                0.15,
				ForegroundExecutionTimeout: 5 * time.Second,
			},
		},
		strategies,
	)
}

// Test the extreme case, where an action always fails on all size
// classes, except the largest. The resulting probability values should
// be very low.
func TestPageRankStrategyCalculatorExtremelyHighProbability(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 1.0, 1.5, 0.001)
	thirtyFailures := (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build()).
		AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
			SetFailed((&wellknown.EmptyBuilder{}).Build()).Build())
	strategies := strategyCalculator.GetStrategies(map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{
		1: thirtyFailures,
		2: thirtyFailures,
		4: thirtyFailures,
		8: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(14).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(15).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(16).Build()).Build()),
	}, []uint32{1, 2, 4, 8}, 15*time.Minute)
	requireEqualStrategies(
		t,
		[]initialsizeclass.Strategy{
			{
				Probability:     0.02,
				RunInBackground: true,
			},
			{
				Probability:     0.02,
				RunInBackground: true,
			},
			{
				Probability:     0.02,
				RunInBackground: true,
			},
		},
		strategies,
	)
}

// Due to measurement inaccuracies of execution times on workers, it may
// be the case that stats messages contain durations that are slightly
// out of bounds. Even in those cases should GetStrategies() and
// GetBackgroundExecutionTimeout() behave correctly and return proper
// results.
func TestPageRankStrategyCalculatorExecutionTimesLargerThanTimeout(t *testing.T) {
	strategyCalculator := newTestPageRankStrategyCalculator(5*time.Second, 1.0, 1.5, 0.001)
	stats := map[uint32]*model_initialsizeclass_pb.PerSizeClassStatsBuilder{
		8: (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions((&model_initialsizeclass_pb.PreviousExecutionBuilder{}).
				SetSucceeded((&wellknown.DurationBuilder{}).
					SetSeconds(151).Build()).Build()),
	}

	requireEqualStrategies(
		t,
		[]initialsizeclass.Strategy{
			{
				Probability:     1.0,
				RunInBackground: true,
			},
		},
		strategyCalculator.GetStrategies(stats, []uint32{1, 2, 4, 8}, 150*time.Second),
	)
	require.Equal(
		t,
		150*time.Second,
		strategyCalculator.GetBackgroundExecutionTimeout(stats, []uint32{1, 2, 4, 8}, 0, 150*time.Second),
	)
}
