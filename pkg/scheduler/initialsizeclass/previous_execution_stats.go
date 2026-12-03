package initialsizeclass

import (
	"maps"
	"math"
	"slices"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_initialsizeclass_pb "bonanza.build/pkg/proto/model/initialsizeclass"
)

// PreviousExecutionStats holds the scheduler's mutable state. The
// individual historical entries are immutable views.
type PreviousExecutionStats struct {
	SizeClasses     map[uint32]*PerSizeClassStats
	LastSeenFailure wellknown.TimestampView
}

// PerSizeClassStats holds the mutable state that the scheduler tracks
// for a single size class: the outcomes of previous executions on
// that size class, and the probability that was last computed by the
// StrategyCalculator returned by NewPageRankStrategyCalculator, which
// is used as the starting point for the next computation.
type PerSizeClassStats struct {
	PreviousExecutions         []model_initialsizeclass_pb.PreviousExecutionView
	InitialPageRankProbability float64
}

// NewPreviousExecutionStatsFromView initializes mutable scheduler state
// from the stored history.
func NewPreviousExecutionStatsFromView(view model_initialsizeclass_pb.PreviousExecutionStatsView) *PreviousExecutionStats {
	stats := &PreviousExecutionStats{LastSeenFailure: view.GetLastSeenFailure()}
	if sizeClasses := view.GetSizeClasses(); !sizeClasses.IsEmpty() {
		stats.SizeClasses = make(map[uint32]*PerSizeClassStats, sizeClasses.Len())
		for sizeClass := range sizeClasses.Values() {
			stats.SizeClasses[sizeClass.GetSizeClass()] = &PerSizeClassStats{
				PreviousExecutions:         sizeClass.GetPreviousExecutions().ToSlice(),
				InitialPageRankProbability: sizeClass.GetInitialPageRankProbability(),
			}
		}
	}
	return stats
}

// Clone returns a snapshot safe to use while the original is updated.
func (s *PreviousExecutionStats) Clone() *PreviousExecutionStats {
	result := &PreviousExecutionStats{LastSeenFailure: s.LastSeenFailure}
	if s.SizeClasses != nil {
		result.SizeClasses = make(map[uint32]*PerSizeClassStats, len(s.SizeClasses))
		for sizeClass, stats := range s.SizeClasses {
			result.SizeClasses[sizeClass] = &PerSizeClassStats{
				PreviousExecutions:         slices.Clone(stats.PreviousExecutions),
				InitialPageRankProbability: stats.InitialPageRankProbability,
			}
		}
	}
	return result
}

// noReferences can be provided to protorecord.NewEmbedded() to embed
// messages stored in PreviousExecutionStats. These messages are stored
// in objects that have no outgoing references.
func noReferences(uint32) *uint32 {
	panic("previous execution stats cannot contain references")
}

// Builder prepares a snapshot for serialization.
func (s *PreviousExecutionStats) Builder() protorecord.PayloadBuilder {
	builder := (&model_initialsizeclass_pb.PreviousExecutionStatsBuilder{}).
		SetLastSeenFailure(protorecord.NewEmbedded(s.LastSeenFailure, noReferences))
	sizeClasses := make([]protorecord.Built[model_initialsizeclass_pb.PerSizeClassStatsView], 0, len(s.SizeClasses))
	for _, sizeClass := range slices.Sorted(maps.Keys(s.SizeClasses)) {
		stats := s.SizeClasses[sizeClass]
		previousExecutions := make([]protorecord.Built[model_initialsizeclass_pb.PreviousExecutionView], 0, len(stats.PreviousExecutions))
		for _, execution := range stats.PreviousExecutions {
			previousExecutions = append(previousExecutions, protorecord.NewEmbedded(execution, noReferences))
		}
		sizeClasses = append(
			sizeClasses,
			(&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
				SetSizeClass(sizeClass).
				SetInitialPageRankProbability(stats.InitialPageRankProbability).
				SetPreviousExecutions(protorecord.BuildRepeatedMessage(previousExecutions...)).
				Build(),
		)
	}
	return builder.SetSizeClasses(protorecord.BuildRepeatedMessage(sizeClasses...))
}

func previousExecutionView(builder *model_initialsizeclass_pb.PreviousExecutionBuilder) model_initialsizeclass_pb.PreviousExecutionView {
	return protorecord.ToView(builder.Build())
}

func executionDurationBuilder(d time.Duration) *wellknown.DurationBuilder {
	return (&wellknown.DurationBuilder{}).SetSeconds(int64(d / time.Second)).SetNanos(int32(d % time.Second))
}

func executionDuration(view wellknown.DurationView) time.Duration {
	seconds, nanos := view.GetSeconds(), time.Duration(view.GetNanos())
	duration := time.Duration(seconds) * time.Second
	result := duration + nanos
	if int64(duration/time.Second) != seconds || (duration < 0 && nanos < 0 && result >= 0) || (duration > 0 && nanos > 0 && result < 0) {
		if seconds < 0 {
			return math.MinInt64
		}
		return math.MaxInt64
	}
	return result
}
