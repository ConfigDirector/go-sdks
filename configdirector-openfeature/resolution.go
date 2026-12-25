package configdirectoropenfeature

import (
	"fmt"

	"github.com/ConfigDirector/go-sdks/configdirector"
	"github.com/open-feature/go-sdk/openfeature"
)

func resolutionDetailFor(key string, details configdirector.EvaluationDetails) openfeature.ProviderResolutionDetail {
	switch details.Reason {
	case configdirector.EvaluationReasonFoundMatch:
		return openfeature.ProviderResolutionDetail{Reason: openfeature.TargetingMatchReason, Variant: variantOf(details)}
	case configdirector.EvaluationReasonRolloutSkippedNoIdentifier, configdirector.EvaluationReasonPrerequisiteNotMet:
		return openfeature.ProviderResolutionDetail{Reason: openfeature.DefaultReason, Variant: variantOf(details)}
	case configdirector.EvaluationReasonValueMissing:
		return openfeature.ProviderResolutionDetail{Reason: openfeature.DefaultReason}
	case configdirector.EvaluationReasonConfigStateMissing:
		return resolutionErrorDetail(openfeature.NewFlagNotFoundResolutionError(fmt.Sprintf("No config with the key %q was found.", key)))
	case configdirector.EvaluationReasonClientNotReady:
		return resolutionErrorDetail(openfeature.NewProviderNotReadyResolutionError("The ConfigDirector client has not received any configs yet."))
	case configdirector.EvaluationReasonTypeMismatch,
		configdirector.EvaluationReasonInvalidNumber,
		configdirector.EvaluationReasonInvalidJSON,
		configdirector.EvaluationReasonInvalidBoolean:
		return typeMismatchDetail(key, string(details.Reason))
	default:
		return resolutionDetailForAnUnknownReason(key, details)
	}
}

func variantOf(details configdirector.EvaluationDetails) string {
	if details.Variation != nil && details.Variation.Name != "" {
		return details.Variation.Name
	}
	return details.ValueID
}

func typeMismatchDetail(key string, explanation string) openfeature.ProviderResolutionDetail {
	return resolutionErrorDetail(openfeature.NewTypeMismatchResolutionError(fmt.Sprintf("The value of %q does not match the requested type (%s).", key, explanation)))
}

func resolutionDetailForAnUnknownReason(key string, details configdirector.EvaluationDetails) openfeature.ProviderResolutionDetail {
	if details.UsedDefault {
		return resolutionErrorDetail(openfeature.NewGeneralResolutionError(fmt.Sprintf("The read of %q returned its default value (%s).", key, details.Reason)))
	}
	return openfeature.ProviderResolutionDetail{Reason: openfeature.UnknownReason, Variant: variantOf(details)}
}

func resolutionErrorDetail(resolutionError openfeature.ResolutionError) openfeature.ProviderResolutionDetail {
	return openfeature.ProviderResolutionDetail{ResolutionError: resolutionError, Reason: openfeature.ErrorReason}
}
