package evaluation

import (
	"slices"
	"strings"
)

const (
	firstChainPosition       = 1
	longestPrerequisiteChain = 5
)

// Prerequisite requires another config to serve the same context one of a list of values, or none
// of them.
type Prerequisite struct {
	ConfigID     string
	Operator     string
	TargetValues []string
}

// ConfigsByID are the configs a prerequisite can name, by id.
type ConfigsByID map[string]Config

func (prerequisite Prerequisite) isMet(dependentConfigChainPosition int, context Context, segments Segments, configsByID ConfigsByID) bool {
	prerequisiteConfig, found := configsByID[prerequisite.ConfigID]
	if !found || dependentConfigChainPosition == longestPrerequisiteChain {
		return false
	}

	served := prerequisiteConfig.serveAtChainPosition(dependentConfigChainPosition+1, context, segments, configsByID)
	servedValueIsListed := slices.Contains(prerequisite.TargetValues, served.Text)
	switch strings.ToLower(prerequisite.Operator) {
	case "is one of":
		return servedValueIsListed
	case "is not one of":
		return !servedValueIsListed
	default:
		return false
	}
}
