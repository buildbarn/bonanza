package analysis

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"bonanza.build/pkg/crypto"
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_executewithstorage "bonanza.build/pkg/model/executewithstorage"
	model_format "bonanza.build/pkg/model/format"
	encryptedaction_pb "bonanza.build/pkg/proto/encryptedaction"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_fetch_pb "bonanza.build/pkg/proto/model/fetch"

	"github.com/buildbarn/bb-storage/pkg/util"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
)

var fetchActionObjectFormat = model_format.NewProto[model_fetch_pb.ActionView]().Format()

func (c *baseComputer[TReference, TMetadata]) ComputeHTTPFileContentsValue(ctx context.Context, key model_analysis_pb.HttpFileContents_KeyView, e HTTPFileContentsEnvironment[TReference, TMetadata]) (PatchedHTTPFileContentsValue[TMetadata], error) {
	actionEncodersValue := e.GetActionEncodersValue(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	actionEncoders, gotActionEncoders := e.GetActionEncodersObject(&model_analysis_pb.ActionEncoders_KeyBuilder{})
	fetchPlatform := e.GetRegisteredFetchPlatformValue(&model_analysis_pb.RegisteredFetchPlatform_KeyBuilder{})
	fileCreationParametersValue := e.GetFileCreationParametersValue(&model_analysis_pb.FileCreationParameters_KeyBuilder{})
	registeredFetchPlatformValue := e.GetRegisteredFetchPlatformValue(&model_analysis_pb.RegisteredFetchPlatform_KeyBuilder{})
	if !actionEncodersValue.IsSet() ||
		!gotActionEncoders ||
		!fetchPlatform.IsSet() ||
		!fileCreationParametersValue.IsSet() ||
		!registeredFetchPlatformValue.IsSet() {
		return PatchedHTTPFileContentsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	fetchPlatformECDHPublicKey, err := crypto.ParsePKIXECDHPublicKey(registeredFetchPlatformValue.Message.GetFetchPlatformPkixPublicKey())
	if err != nil {
		return PatchedHTTPFileContentsValue[TMetadata]{}, fmt.Errorf("invalid fetch platform PKIX public key: %w", err)
	}

	fetchOptions := key.GetFetchOptions()
	if !fetchOptions.IsSet() {
		return PatchedHTTPFileContentsValue[TMetadata]{}, errors.New("no fetch options provided")
	}

	target := fetchOptions.GetTarget()
	if !target.IsSet() {
		return PatchedHTTPFileContentsValue[TMetadata]{}, errors.New("no target provided")
	}

	referenceFormat := c.referenceFormat
	createdAction, err := model_core.MarshalAndEncodeDeterministic(
		model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferencePatcher[TMetadata]) *model_fetch_pb.ActionBuilder {
			return (&model_fetch_pb.ActionBuilder{}).
				SetFileCreationParameters(model_core.Patch(e, model_core.Nested(fileCreationParametersValue, fileCreationParametersValue.Message.GetFileCreationParameters())).Merge(patcher)).
				SetTarget(protorecord.NewEmbedded(target, noReferences))
		}).ToMarshaler(model_format.Builder[*model_fetch_pb.ActionBuilder]{}),
		referenceFormat,
		actionEncoders.Encoder,
	)
	if err != nil {
		return PatchedHTTPFileContentsValue[TMetadata]{}, err
	}
	capturedAction, err := createdAction.Value.Capture(ctx, e)
	if err != nil {
		return PatchedHTTPFileContentsValue[TMetadata]{}, err
	}

	// Compute a stable fingerprint for this action. Assume that
	// only the URLs in the target to be fetched contribute to the
	// amount of time it takes to fulfil the request.
	stableFingerprint := sha256.Sum256(util.Must(protorecord.Marshal(model_core.NewTopLevelAny(
		model_fetch_pb.TargetView{}.Type(),
		(&model_fetch_pb.TargetBuilder{}).SetUrls(protorecord.NewEmbedded(target.GetUrls(), noReferences)),
	))))

	actionReference := model_core.CopyDecodable(
		createdAction,
		e.ReferenceObject(capturedAction),
	)
	var resultReference *model_core.Decodable[TReference]
	var errExecution error
	for update := range c.executionClient.RunAction(
		ctx,
		fetchPlatformECDHPublicKey,
		&model_executewithstorage.Action[TReference]{
			Reference: &actionReference,
			Encoders:  actionEncodersValue.Message.GetActionEncoders(),
			Format:    fetchActionObjectFormat,
		},
		encryptedaction_pb.Action_AdditionalData_builder{
			StableFingerprint: stableFingerprint[:],
			ExecutionTimeout:  &durationpb.Duration{Seconds: 3600},
		}.Build(),
		&resultReference,
		&errExecution,
	) {
		// Report the number of bytes downloaded by the fetcher.
		// The fetcher does not provide an event reference if
		// the event message is empty.
		if !update.HasEvent {
			continue
		}
		var event model_fetch_pb.EventView
		if update.Event != nil {
			m, err := actionEncoders.Readers.FetchEvent.ReadObject(ctx, *update.Event)
			if err != nil {
				return PatchedHTTPFileContentsValue[TMetadata]{}, fmt.Errorf("failed to read execution event: %w", err)
			}
			event = m.Message
		}
		e.ReportHTTPFileContentsProgress((&model_analysis_pb.HttpFileContents_ProgressBuilder{}).
			SetDownloaded((&model_evaluation_pb.ProgressCounterBuilder{}).
				SetCurrent(event.GetDownloadedSizeBytes()).
				SetTotal(event.GetTotalSizeBytes()).
				SetUnit(model_evaluation_pb.ProgressCounter_BYTES).Build()))
	}
	if errExecution != nil {
		return PatchedHTTPFileContentsValue[TMetadata]{}, errExecution
	}
	if resultReference == nil {
		return PatchedHTTPFileContentsValue[TMetadata]{}, errors.New("fetcher did not return a result")
	}

	result, err := actionEncoders.Readers.FetchResult.ReadObject(ctx, *resultReference)
	if err != nil {
		return PatchedHTTPFileContentsValue[TMetadata]{}, fmt.Errorf("failed to read completion event: %w", err)
	}

	switch result.Message.WhichOutcome() {
	case model_fetch_pb.Result_Success_case:
		success := model_core.Patch(e, model_core.Nested(result, result.Message.GetSuccess()))
		return model_core.NewPatchedMessage(
			(&model_analysis_pb.HttpFileContents_ValueBuilder{}).SetExists(success.Message),
			success.Patcher,
		), nil
	case model_fetch_pb.Result_Failure_case:
		err := status.ErrorProto(result.Message.GetFailure().ToProto())
		if fetchOptions.GetAllowFail() || status.Code(err) == codes.NotFound {
			return model_core.NewSimplePatchedMessage[TMetadata](
				&model_analysis_pb.HttpFileContents_ValueBuilder{},
			), nil
		}
		return PatchedHTTPFileContentsValue[TMetadata]{}, fmt.Errorf("failed to fetch file: %w", err)
	default:
		return PatchedHTTPFileContentsValue[TMetadata]{}, errors.New("unknown fetch result type")
	}
}
