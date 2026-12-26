package configdirector_test

import (
	"fmt"
	"maps"
	"testing"

	"github.com/ConfigDirector/go-sdks/configdirector"
	"github.com/stretchr/testify/require"
)

const (
	newCheckoutID          = "11111111-1111-4111-8111-111111111111"
	expressPayID           = "22222222-2222-4222-8222-222222222222"
	internalStaffSegmentID = "segment-internal-staff"
)

var (
	ana  = configdirector.UserContext{ID: "ana", Traits: map[string]any{"betaTester": true, "plan": "team"}}
	ben  = configdirector.UserContext{ID: "ben", Traits: map[string]any{"plan": "free"}}
	cleo = configdirector.UserContext{ID: "cleo", Traits: map[string]any{"plan": "team"}}
	dev  = configdirector.UserContext{ID: "dev", Traits: map[string]any{"email": "dev@storefront.example", "plan": "free"}}
)

func withTargetField(config map[string]any, name string, value any) map[string]any {
	return withField(config, "target", withField(config["target"].(map[string]any), name, value))
}

func withPrerequisites(config map[string]any, notMetValue string, prerequisites ...map[string]any) map[string]any {
	target := maps.Clone(config["target"].(map[string]any))
	target["prerequisites"] = prerequisites
	target["prerequisitesNotMetValue"] = notMetValue
	target["prerequisitesNotMetValueId"] = "value-" + config["key"].(string) + "-not-met"
	return withField(config, "target", target)
}

func prerequisiteServing(configID string, targetValues ...string) map[string]any {
	return map[string]any{"configId": configID, "operator": "is one of", "targetValues": targetValues}
}

func newCheckoutConfig() map[string]any {
	halfOfEveryoneElse := withField(percentageRule("new-checkout-rule-2", share("new-checkout-enabled", 50, "true")), "order", 1)
	config := configOf("new-checkout", "boolean", "false",
		valueRule("new-checkout-rule-1", 0, "true", inSegment(betaTestersSegmentID)),
		halfOfEveryoneElse,
	)
	return withField(config, "id", newCheckoutID)
}

func newCheckoutForEveryone() map[string]any {
	return withField(boolConfig("new-checkout", "true"), "id", newCheckoutID)
}

func expressPayConfig() map[string]any {
	config := configOf("express-pay", "boolean", "false",
		valueRule("express-pay-rule-1", 0, "true", traitEquals("/plan", "team")),
		valueRule("express-pay-rule-2", 1, "true", inSegment(internalStaffSegmentID)),
	)
	return withPrerequisites(withField(config, "id", expressPayID), "false", prerequisiteServing(newCheckoutID, "true"))
}

func checkoutTextExperiment() map[string]any {
	everyoneInTreatment := percentageRule(rolloutRuleID, withField(treatmentShare(), "percentage", 100.0))
	experiment := withField(experimentConfig("checkout-cta-copy", everyoneInTreatment), "id", "33333333-3333-4333-8333-333333333333")
	experiment = withPrerequisites(experiment, unnamedText, prerequisiteServing(newCheckoutID, "true"))
	return withTargetField(experiment, "prerequisitesNotMetVariationId", unnamedVariationID)
}

func withStorefrontSegments(payload payloadBuilder) payloadBuilder {
	return payload.
		withSegmentDefinition(betaTestersSegmentID, map[string]any{"groups": []any{[]any{traitEquals("/betaTester", "true")}}}).
		withSegmentDefinition(internalStaffSegmentID, map[string]any{
			"groups": []any{[]any{traitCondition("/email", "ends with any of", "text", "@storefront.example")}},
		})
}

func storefrontPayload() payloadBuilder {
	return withStorefrontSegments(fullPayload(newCheckoutConfig(), expressPayConfig()))
}

func experimentPayload() payloadBuilder {
	return withStorefrontSegments(fullPayload(newCheckoutConfig(), checkoutTextExperiment()))
}

func chainKey(position int) string {
	return fmt.Sprintf("chain-%d", position)
}

func chainConfigServing(position int, value string) map[string]any {
	return textConfig(chainKey(position), value)
}

func underItsOldKey(config map[string]any) map[string]any {
	return withField(config, "key", "old-"+config["key"].(string))
}

func chainConfigRequiring(position int, prerequisitePositions ...int) map[string]any {
	prerequisites := []map[string]any{}
	for _, prerequisitePosition := range prerequisitePositions {
		prerequisites = append(prerequisites, prerequisiteServing("config-"+chainKey(prerequisitePosition), "open"))
	}
	return withPrerequisites(chainConfigServing(position, "open"), "closed", prerequisites...)
}

func evaluate(t *testing.T, client *configdirector.Client, key string, defaultValue any, userContext configdirector.UserContext) configdirector.Evaluation {
	t.Helper()
	evaluated, err := client.Evaluate(key, defaultValue, userContext)
	require.NoError(t, err)
	return evaluated
}

func TestAContextThatMeetsThePrerequisiteIsServedTheRuleItMatches(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	evaluated := evaluate(t, client, "express-pay", false, ana)

	require.Equal(t, configdirector.Evaluation{
		Key:         "express-pay",
		Value:       true,
		Reason:      configdirector.EvaluationReasonFoundMatch,
		ValueID:     "value-express-pay-rule-1",
		UserContext: ana,
	}, evaluated)
}

func TestAContextThatMeetsThePrerequisiteAndMatchesNoRuleIsServedTheDefaultTargetingRuleValue(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	evaluated := evaluate(t, client, "express-pay", true, ben)

	require.Equal(t, configdirector.Evaluation{
		Key:         "express-pay",
		Value:       false,
		Reason:      configdirector.EvaluationReasonFoundMatch,
		ValueID:     "value-express-pay-default",
		UserContext: ben,
	}, evaluated)
}

func TestAContextThatFailsThePrerequisiteIsServedTheNotMetValue(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	evaluated := evaluate(t, client, "express-pay", true, cleo)

	require.Equal(t, configdirector.Evaluation{
		Key:         "express-pay",
		Value:       false,
		UsedDefault: false,
		Reason:      configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID:     "value-express-pay-not-met",
		UserContext: cleo,
	}, evaluated)
}

func TestAContextInASegmentOfTheConfigsOwnRulesThatFailsThePrerequisiteIsServedTheNotMetValue(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	evaluated := evaluate(t, client, "express-pay", true, dev)

	require.Equal(t, configdirector.Evaluation{
		Key:         "express-pay",
		Value:       false,
		UsedDefault: false,
		Reason:      configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID:     "value-express-pay-not-met",
		UserContext: dev,
	}, evaluated)
}

func TestATypedReadReturnsTheNotMetValueAndItsDetails(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	value, details := client.BoolValueDetails("express-pay", true, cleo)

	require.False(t, value)
	require.Equal(t, configdirector.EvaluationDetails{
		Reason:  configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID: "value-express-pay-not-met",
	}, details)
}

func TestATypedReadReturnsTheValueTheTargetingRulesServeAContextThatMeetsThePrerequisite(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	value := client.BoolValue("express-pay", false, ana)

	require.True(t, value)
}

func TestTheNotMetValueCarriesItsVariation(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, experimentPayload())

	evaluated := evaluate(t, client, "checkout-cta-copy", "fallback", cleo)

	require.Equal(t, configdirector.Evaluation{
		Key:         "checkout-cta-copy",
		Value:       unnamedText,
		UsedDefault: false,
		Reason:      configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID:     "value-checkout-cta-copy-not-met",
		UserContext: cleo,
		Variation:   &configdirector.Variation{ID: unnamedVariationID, Name: ""},
	}, evaluated)
}

func TestAJSONReadDecodesTheNotMetValue(t *testing.T) {
	t.Parallel()
	gatedLimits := withPrerequisites(jsonConfig("limits", `{"max":20,"min":1}`), `{"max":2,"min":1}`, prerequisiteServing(newCheckoutID, "true"))
	client, _ := newReadyClientAgainst(t, withStorefrontSegments(fullPayload(newCheckoutConfig(), gatedLimits)))

	target := limits{Max: 5, Min: 5}
	details, err := client.JSONValueDetails("limits", &target, cleo)

	require.NoError(t, err)
	require.Equal(t, limits{Max: 2, Min: 1}, target)
	require.Equal(t, configdirector.EvaluationDetails{
		Reason:  configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID: "value-limits-not-met",
	}, details)
}

func TestAPrerequisiteOnAConfigThePayloadDoesNotHoldIsNotMet(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, withStorefrontSegments(fullPayload(expressPayConfig())))

	evaluated := evaluate(t, client, "express-pay", true, ana)

	require.Equal(t, configdirector.Evaluation{
		Key:         "express-pay",
		Value:       false,
		UsedDefault: false,
		Reason:      configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID:     "value-express-pay-not-met",
		UserContext: ana,
	}, evaluated)
}

func TestThePrerequisitesOfAChainOfFiveConfigsAreMet(t *testing.T) {
	t.Parallel()
	client := newReadyClientServing(t,
		chainConfigRequiring(1, 2),
		chainConfigRequiring(2, 3),
		chainConfigRequiring(3, 4),
		chainConfigRequiring(4, 5),
		chainConfigServing(5, "open"),
	)

	value, details := client.StringValueDetails("chain-1", "fallback", cleo)

	require.Equal(t, "open", value)
	require.Equal(t, foundMatch("value-chain-1-default"), details)
}

func TestAPrerequisiteWhoseCheckWouldEvaluateTheSixthConfigOfAChainIsNotMet(t *testing.T) {
	t.Parallel()
	client := newReadyClientServing(t,
		chainConfigRequiring(1, 2),
		chainConfigRequiring(2, 3),
		chainConfigRequiring(3, 4),
		chainConfigRequiring(4, 5),
		chainConfigRequiring(5, 6),
		chainConfigServing(6, "open"),
	)

	value, details := client.StringValueDetails("chain-1", "fallback", cleo)

	require.Equal(t, "closed", value)
	require.Equal(t, configdirector.EvaluationDetails{
		Reason:  configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID: "value-chain-1-not-met",
	}, details)
}

func TestANotMetValueThatCannotBeReadAsTheRequestedTypeFallsBack(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	value, details := client.StringValueDetails("express-pay", "fallback", cleo)

	require.Equal(t, "fallback", value)
	require.Equal(t, usedDefault(configdirector.EvaluationReasonTypeMismatch), details)
}

func TestAConfigWhosePrerequisitesFieldIsNullRunsItsRules(t *testing.T) {
	t.Parallel()
	config := withTargetField(configOf("express-pay", "boolean", "false", valueRule("team-plan", 0, "true", traitEquals("/plan", "team"))), "prerequisites", nil)
	client := newReadyClientServing(t, config)

	value, details := client.BoolValueDetails("express-pay", false, cleo)

	require.True(t, value)
	require.Equal(t, foundMatch("value-team-plan"), details)
}

func TestCheckingAPrerequisiteFiresOnConfigEvaluatedOnlyForTheConfigThatWasRead(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())
	evaluations := newRecorder[configdirector.Evaluation]()
	client.OnConfigEvaluated(evaluations.record)

	client.BoolValue("express-pay", true, cleo)

	require.Equal(t, []configdirector.Evaluation{{
		Key:         "express-pay",
		Value:       false,
		UsedDefault: false,
		Reason:      configdirector.EvaluationReasonPrerequisiteNotMet,
		ValueID:     "value-express-pay-not-met",
		UserContext: cleo,
	}}, evaluations.received())
}

func TestAReadServedTheNotMetValueReportsOneEvaluationAndNoneOfThePrerequisiteConfig(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, storefrontPayload())

	client.BoolValue("express-pay", true, cleo)

	aggregated := onlyEventOf(t, reportAfterClosing(t, client, server))
	require.Equal(t, 1, aggregated.Count)
	require.Equal(t, evaluatedConfigEvent{
		ContextID:        new("cleo"),
		ContextKind:      new("user"),
		Key:              "express-pay",
		Type:             new("boolean"),
		DefaultValue:     inline("true"),
		RequestedType:    "bool",
		EvaluatedValue:   inline("false"),
		EvaluatedValueID: new("value-express-pay-not-met"),
		UsedDefault:      false,
		EvaluationReason: "prerequisite-not-met",
	}, aggregated.Event)
}

func TestAReadServedTheNotMetValueReportsItsVariationWithoutTheRuleOrShareOfTheConfigsRollout(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, experimentPayload())

	client.StringValue("checkout-cta-copy", "fallback", cleo)

	require.Equal(t, evaluatedConfigEvent{
		ContextID:        new("cleo"),
		ContextKind:      new("user"),
		Key:              "checkout-cta-copy",
		Type:             new("string"),
		DefaultValue:     inline("fallback"),
		RequestedType:    "string",
		EvaluatedValue:   inline(unnamedText),
		EvaluatedValueID: new("value-checkout-cta-copy-not-met"),
		UsedDefault:      false,
		EvaluationReason: "prerequisite-not-met",
		VariationID:      new(unnamedVariationID),
	}, onlyEventOf(t, reportAfterClosing(t, client, server)).Event)
}

func TestAReadThatMeetsThePrerequisiteReportsTheRuleShareAndVariationOfTheRolloutThatServedIt(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, experimentPayload())

	client.StringValue("checkout-cta-copy", "fallback", ana)

	require.Equal(t, evaluatedConfigEvent{
		ContextID:        new("ana"),
		ContextKind:      new("user"),
		Key:              "checkout-cta-copy",
		Type:             new("string"),
		DefaultValue:     inline("fallback"),
		RequestedType:    "string",
		EvaluatedValue:   inline(treatmentText),
		EvaluatedValueID: new(treatmentValueID),
		UsedDefault:      false,
		EvaluationReason: "found-match",
		RuleID:           new(rolloutRuleID),
		ShareID:          new(treatmentShareID),
		VariationID:      new(treatmentVariationID),
	}, onlyEventOf(t, reportAfterClosing(t, client, server)).Event)
}

func TestAllConfigsCarriesTheNotMetValueForAContextThatFailsThePrerequisite(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	states := client.AllConfigs(cleo)

	require.Equal(t, []configdirector.ConfigState{
		{
			ID:      expressPayID,
			Key:     "express-pay",
			Type:    configdirector.ConfigTypeBoolean,
			Value:   "false",
			ValueID: "value-express-pay-not-met",
		},
		{
			ID:      newCheckoutID,
			Key:     "new-checkout",
			Type:    configdirector.ConfigTypeBoolean,
			Value:   "false",
			ValueID: "value-new-checkout-default",
		},
	}, states)
}

func TestAllConfigsCarriesTheVariationOfTheNotMetValueAndNoRuleOrShare(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, experimentPayload())

	states := client.AllConfigs(cleo, "checkout-cta-copy")

	require.Equal(t, []configdirector.ConfigState{{
		ID:        "33333333-3333-4333-8333-333333333333",
		Key:       "checkout-cta-copy",
		Type:      configdirector.ConfigTypeString,
		Value:     unnamedText,
		ValueID:   "value-checkout-cta-copy-not-met",
		Variation: &configdirector.Variation{ID: unnamedVariationID, Name: ""},
	}}, states)
}

func TestAllConfigsChecksAPrerequisiteConfigTheRequestedKeysLeaveOut(t *testing.T) {
	t.Parallel()
	client, _ := newReadyClientAgainst(t, storefrontPayload())

	states := client.AllConfigs(ana, "express-pay")

	require.Equal(t, []configdirector.ConfigState{{
		ID:      expressPayID,
		Key:     "express-pay",
		Type:    configdirector.ConfigTypeBoolean,
		Value:   "true",
		ValueID: "value-express-pay-rule-1",
	}}, states)
}

func TestAnUpdateThatCarriesOnlyAPrerequisiteConfigReportsItsDependentConfigAndFiresItsWatch(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, storefrontPayload().withConfig("dark-mode", boolConfig("dark-mode", "true")))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	expressPayValues := newRecorder[bool]()
	darkModeValues := newRecorder[bool]()
	client.WatchBool("express-pay", false, cleo, expressPayValues.record)
	client.WatchBool("dark-mode", false, cleo, darkModeValues.record)
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(newCheckoutForEveryone()).json())
	server.send(deltaPayload(boolConfig("dark-mode", "false")).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"express-pay", "new-checkout"}, RemovedKeys: []string{}}, updates.next(t))
	require.True(t, expressPayValues.next(t))
	require.False(t, darkModeValues.next(t))
	require.Empty(t, darkModeValues.received())
	require.Empty(t, expressPayValues.received())
}

func TestAnUpdateReachesEveryConfigThatDependsOnTheCarriedConfigThroughAChain(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2), chainConfigRequiring(2, 3), chainConfigServing(3, "open")))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	firstConfigValues := newRecorder[string]()
	secondConfigValues := newRecorder[string]()
	client.OnConfigsUpdated(updates.record)
	client.WatchString("chain-1", "fallback", noUser, firstConfigValues.record)
	client.WatchString("chain-2", "fallback", noUser, secondConfigValues.record)

	server.send(deltaPayload(chainConfigServing(3, "shut")).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"chain-1", "chain-2", "chain-3"}, RemovedKeys: []string{}}, updates.next(t))
	require.Equal(t, "closed", firstConfigValues.next(t))
	require.Equal(t, "closed", secondConfigValues.next(t))
}

func TestAnUpdateThatCarriesOnlyASegmentOfThePrerequisiteConfigsRulesReachesItsDependentConfig(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, storefrontPayload())
	updates := newRecorder[configdirector.ConfigsUpdated]()
	values := newRecorder[bool]()
	client.OnConfigsUpdated(updates.record)
	client.WatchBool("express-pay", false, cleo, values.record)

	server.send(deltaPayload().withSegment(betaTestersSegmentID, "team").json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"express-pay", "new-checkout"}, RemovedKeys: []string{}}, updates.next(t))
	require.True(t, values.next(t))
}

func TestAnUpdateReachesAConfigWhoseSecondPrerequisiteIsOnTheCarriedConfig(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2, 3), chainConfigServing(2, "open"), chainConfigServing(3, "open")))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	values := newRecorder[string]()
	client.OnConfigsUpdated(updates.record)
	client.WatchString("chain-1", "fallback", noUser, values.record)

	server.send(deltaPayload(chainConfigServing(3, "shut")).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"chain-1", "chain-3"}, RemovedKeys: []string{}}, updates.next(t))
	require.Equal(t, "closed", values.next(t))
}

func TestAPrerequisiteConfigOfAnEarlierPayloadIsStillCheckedAfterAnUpdateThatDoesNotCarryIt(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, storefrontPayload())
	updates := newRecorder[configdirector.ConfigsUpdated]()
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(boolConfig("dark-mode", "true")).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"dark-mode"}, RemovedKeys: []string{}}, updates.next(t))
	value, details := client.BoolValueDetails("express-pay", false, ana)
	require.True(t, value)
	require.Equal(t, foundMatch("value-express-pay-rule-1"), details)
}

func TestAnUpdateThatCarriesADependentConfigWithItsPrerequisiteConfigReportsItOnce(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, storefrontPayload())
	updates := newRecorder[configdirector.ConfigsUpdated]()
	values := newRecorder[bool]()
	client.WatchBool("express-pay", false, cleo, values.record)
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(newCheckoutForEveryone(), expressPayConfig()).json())
	server.send(deltaPayload(boolConfig("dark-mode", "true")).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"express-pay", "new-checkout"}, RemovedKeys: []string{}}, updates.next(t))
	updates.next(t)
	require.Equal(t, []bool{true}, values.received())
}

func TestAnUpdateReportsEachOfTwoConfigsThatAreEachOthersPrerequisiteOnce(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2), chainConfigRequiring(2, 1)))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(chainConfigRequiring(1, 2)).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"chain-1", "chain-2"}, RemovedKeys: []string{}}, updates.next(t))
}

func TestAPrerequisiteOnARenamedConfigIsCheckedAgainstTheUpdateThatCarriedOnlyItsCurrentKey(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2), chainConfigServing(2, "shut"), underItsOldKey(chainConfigServing(2, "shut"))))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(chainConfigServing(2, "open")).json())
	updates.next(t)

	require.Equal(t, "open", evaluate(t, client, "chain-2", "fallback", noUser).Value)
	require.Equal(t, "open", evaluate(t, client, "chain-1", "fallback", noUser).Value)
}

func TestAPrerequisiteOnARenamedConfigIsStillCheckedAgainstItsNewestDefinitionAfterAnUpdateOfAnotherConfig(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2), chainConfigServing(2, "shut"), underItsOldKey(chainConfigServing(2, "shut"))))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(chainConfigServing(2, "open")).json())
	updates.next(t)
	server.send(deltaPayload(chainConfigServing(3, "open")).json())
	updates.next(t)

	require.Equal(t, "open", evaluate(t, client, "chain-1", "fallback", noUser).Value)
}

func TestTheOldKeyOfARenamedConfigIsStillServedAfterAnUpdateThatCarriesOnlyItsNewKey(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(underItsOldKey(chainConfigServing(2, "open"))))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(chainConfigServing(2, "open")).json())
	updates.next(t)

	require.Equal(t, "open", evaluate(t, client, "chain-2", "fallback", noUser).Value)
	require.Equal(t, "open", evaluate(t, client, "old-chain-2", "fallback", noUser).Value)
}

func TestAPrerequisiteIsNotMetOnceItsConfigsKeyBelongsToAConfigWithAnotherID(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2), chainConfigServing(2, "open")))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	client.OnConfigsUpdated(updates.record)

	server.send(deltaPayload(withField(chainConfigServing(2, "open"), "id", "config-chain-3")).json())
	updates.next(t)

	require.Equal(t, "open", evaluate(t, client, "chain-2", "fallback", noUser).Value)
	require.Equal(t, "closed", evaluate(t, client, "chain-1", "fallback", noUser).Value)
}

func TestAnUpdateThatGivesAPrerequisiteConfigsKeyToAnotherIDReportsItsDependentConfigAndFiresItsWatch(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2), chainConfigServing(2, "open")))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	values := newRecorder[string]()
	client.OnConfigsUpdated(updates.record)
	client.WatchString("chain-1", "fallback", noUser, values.record)

	server.send(deltaPayload(withField(chainConfigServing(2, "open"), "id", "config-chain-3")).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"chain-1", "chain-2"}, RemovedKeys: []string{}}, updates.next(t))
	require.Equal(t, "closed", values.next(t))
}

func TestAFullUpdateThatDropsThePrerequisiteConfigOfAnUnreadableConfigReportsThatConfigAndFiresItsWatch(t *testing.T) {
	t.Parallel()
	client, server := newReadyClientAgainst(t, fullPayload(chainConfigRequiring(1, 2), chainConfigServing(2, "open")))
	updates := newRecorder[configdirector.ConfigsUpdated]()
	values := newRecorder[string]()
	client.OnConfigsUpdated(updates.record)
	client.WatchString("chain-1", "fallback", noUser, values.record)

	server.send(fullPayload(map[string]any{"key": "chain-1"}).json())

	require.Equal(t, configdirector.ConfigsUpdated{Keys: []string{"chain-1"}, RemovedKeys: []string{"chain-2"}}, updates.next(t))
	require.Equal(t, "closed", values.next(t))
}
