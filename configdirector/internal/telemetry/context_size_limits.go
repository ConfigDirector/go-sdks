package telemetry

import (
	"unicode/utf8"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
)

const (
	contextIdentifierMaximumCharacters = 256
	contextNameMaximumCharacters       = 256
	contextTraitsMaximumJSONBytes      = 65_536
)

type contextSizeLimitReason string

const (
	identifierTooLong contextSizeLimitReason = "identifier-too-long"
	nameTooLong       contextSizeLimitReason = "name-too-long"
	traitsTooLarge    contextSizeLimitReason = "traits-too-large"
)

func firstSizeLimitPassedBy(context Context) (reason contextSizeLimitReason, passed bool) {
	switch {
	case hasMoreCharactersThan(contextIdentifierMaximumCharacters, context.ID):
		return identifierTooLong, true
	case hasMoreCharactersThan(contextNameMaximumCharacters, context.Name):
		return nameTooLong, true
	case hasMoreJSONBytesThan(contextTraitsMaximumJSONBytes, context.Traits):
		return traitsTooLarge, true
	default:
		return "", false
	}
}

func hasMoreCharactersThan(maximumCharacters int, text string) bool {
	return len(text) > maximumCharacters && utf8.RuneCountInString(text) > maximumCharacters
}

func hasMoreJSONBytesThan(maximumBytes int, traits map[string]any) bool {
	traitsJSON, err := transport.JSONWithoutHTMLEscaping(traits)
	return err == nil && len(traitsJSON) > maximumBytes
}
