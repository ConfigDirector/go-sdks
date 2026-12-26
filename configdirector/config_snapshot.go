package configdirector

import (
	"maps"
	"slices"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/evaluation"
)

type configSnapshot struct {
	configs     map[string]configDefinition
	configsByID evaluation.ConfigsByID
	segments    evaluation.Segments
}

func newestConfigsByID(previousConfigsByID evaluation.ConfigsByID, heldConfigs, receivedConfigs map[string]configDefinition) evaluation.ConfigsByID {
	configsByID := make(evaluation.ConfigsByID, len(heldConfigs))
	for _, definition := range heldConfigs {
		if previouslyNewestConfig, found := previousConfigsByID[definition.id]; found {
			configsByID[definition.id] = previouslyNewestConfig
		}
	}
	for _, definition := range receivedConfigs {
		configsByID[definition.id] = definition.evaluationConfig()
	}
	return configsByID
}

func (snapshot *configSnapshot) withPayload(payload serverPayload) *configSnapshot {
	if snapshot != nil && payload.kind == payloadKindDelta {
		return snapshot.mergedWith(payload)
	}
	return snapshot.replacedBy(payload)
}

func (snapshot *configSnapshot) replacedBy(payload serverPayload) *configSnapshot {
	configs := make(map[string]configDefinition, len(payload.configs))
	segments := make(evaluation.Segments, len(payload.segments))
	maps.Copy(configs, payload.configs)
	maps.Copy(segments, payload.segments)
	if snapshot == nil {
		return &configSnapshot{configs: configs, configsByID: newestConfigsByID(nil, configs, payload.configs), segments: segments}
	}
	for _, key := range payload.unreadableConfigKeys() {
		if heldDefinition, found := snapshot.configs[key]; found {
			configs[key] = heldDefinition
		}
	}
	for _, segmentID := range payload.unreadableSegmentIDs() {
		if heldDefinition, found := snapshot.segments[segmentID]; found {
			segments[segmentID] = heldDefinition
		}
	}
	return &configSnapshot{
		configs:     configs,
		configsByID: newestConfigsByID(snapshot.configsByID, configs, payload.configs),
		segments:    segments,
	}
}

func (snapshot *configSnapshot) mergedWith(payload serverPayload) *configSnapshot {
	configs := maps.Clone(snapshot.configs)
	segments := maps.Clone(snapshot.segments)
	maps.Copy(configs, payload.configs)
	maps.Copy(segments, payload.segments)
	return &configSnapshot{
		configs:     configs,
		configsByID: newestConfigsByID(snapshot.configsByID, configs, payload.configs),
		segments:    segments,
	}
}

func (snapshot *configSnapshot) servedConfigOf(key string, context evaluation.Context) (servedConfig, bool) {
	definition, found := snapshot.configs[key]
	if !found {
		return servedConfig{}, false
	}
	return definition.evaluatedFor(context, snapshot.segments, snapshot.configsByID), true
}

func (snapshot *configSnapshot) statesOf(keys []string, context evaluation.Context) []ConfigState {
	states := make([]ConfigState, 0, len(keys))
	for _, key := range keys {
		if config, found := snapshot.servedConfigOf(key, context); found {
			states = append(states, config.state)
		}
	}
	return states
}

func (snapshot *configSnapshot) keys() []string {
	return slices.Sorted(maps.Keys(snapshot.configs))
}

func (snapshot *configSnapshot) changesFrom(previous *configSnapshot, payload serverPayload) ConfigsUpdated {
	updated := ConfigsUpdated{Keys: snapshot.keysUpdatedBy(payload, previous), RemovedKeys: []string{}}
	if previous != nil {
		for _, key := range previous.keys() {
			if _, held := snapshot.configs[key]; !held {
				updated.RemovedKeys = append(updated.RemovedKeys, key)
			}
		}
	}
	return updated
}

func (snapshot *configSnapshot) keysUpdatedBy(payload serverPayload, previous *configSnapshot) []string {
	listedKeys := map[string]struct{}{}
	newlyListedConfigIDs := map[string]struct{}{}
	for key, definition := range snapshot.configs {
		_, carried := payload.configs[key]
		if carried || definition.usesAnySegment(payload.segments) {
			listedKeys[key] = struct{}{}
			newlyListedConfigIDs[definition.id] = struct{}{}
		}
	}
	if previous != nil {
		for key, definition := range previous.configs {
			_, listed := listedKeys[key]
			_, held := snapshot.configs[key]
			if listed || !held {
				newlyListedConfigIDs[definition.id] = struct{}{}
			}
		}
	}
	for len(newlyListedConfigIDs) > 0 {
		dependentConfigIDs := map[string]struct{}{}
		for key, definition := range snapshot.configs {
			_, listed := listedKeys[key]
			if !listed && definition.hasPrerequisiteOnAnyConfig(newlyListedConfigIDs) {
				listedKeys[key] = struct{}{}
				dependentConfigIDs[definition.id] = struct{}{}
			}
		}
		newlyListedConfigIDs = dependentConfigIDs
	}
	keys := slices.AppendSeq([]string{}, maps.Keys(listedKeys))
	slices.Sort(keys)
	return keys
}

type servedConfig struct {
	state  ConfigState
	reason EvaluationReason
}

func (config servedConfig) holdsAValue() bool {
	return config.reason == EvaluationReasonFoundMatch ||
		config.reason == EvaluationReasonRolloutSkippedNoIdentifier ||
		config.reason == EvaluationReasonPrerequisiteNotMet
}

func (definition configDefinition) evaluationConfig() evaluation.Config {
	return evaluation.Config{ID: definition.id, TargetingRules: definition.targetingRules}
}

func (definition configDefinition) evaluatedFor(context evaluation.Context, segments evaluation.Segments, configsByID evaluation.ConfigsByID) servedConfig {
	servedValue := evaluation.Evaluate(definition.evaluationConfig(), context, segments, configsByID)
	return servedConfig{
		state: ConfigState{
			ID:        definition.id,
			Key:       definition.key,
			Type:      definition.configType,
			Value:     servedValue.Text,
			ValueID:   servedValue.ValueID,
			Variation: definition.variationWithID(servedValue.VariationID),
			RuleID:    servedValue.RuleID,
			ShareID:   servedValue.ShareID,
		},
		reason: reasonFor(servedValue),
	}
}

func reasonFor(servedValue evaluation.ServedValue) EvaluationReason {
	switch {
	case servedValue.PrerequisiteNotMet:
		return EvaluationReasonPrerequisiteNotMet
	case servedValue.RolloutSkippedNoIdentifier:
		return EvaluationReasonRolloutSkippedNoIdentifier
	default:
		return EvaluationReasonFoundMatch
	}
}

func (definition configDefinition) variationWithID(id string) *Variation {
	variation, found := definition.variations[id]
	if !found {
		return nil
	}
	return &variation
}

func (definition configDefinition) usesAnySegment(segments evaluation.Segments) bool {
	for _, rule := range definition.targetingRules.Rules {
		for _, condition := range rule.Conditions {
			if segmentCondition, isSegment := condition.(evaluation.SegmentCondition); isSegment {
				if _, carried := segments[segmentCondition.SegmentID]; carried {
					return true
				}
			}
		}
	}
	return false
}

func (definition configDefinition) hasPrerequisiteOnAnyConfig(configIDs map[string]struct{}) bool {
	for _, prerequisite := range definition.targetingRules.Prerequisites {
		if _, found := configIDs[prerequisite.ConfigID]; found {
			return true
		}
	}
	return false
}
