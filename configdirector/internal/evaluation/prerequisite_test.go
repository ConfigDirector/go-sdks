package evaluation

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	gateID       = "33333333-3333-4333-8333-333333333333"
	secondGateID = "44444444-4444-4444-8444-444444444444"
	dependentID  = "55555555-5555-4555-8555-555555555555"
)

func configServing(id string, value string) Config {
	return Config{ID: id, TargetingRules: TargetingRules{DefaultValue: value, DefaultValueID: "id-of-" + value}}
}

func prerequisiteOn(configID string, operator string, targetValues ...string) Prerequisite {
	return Prerequisite{ConfigID: configID, Operator: operator, TargetValues: targetValues}
}

func dependentOn(prerequisites ...Prerequisite) Config {
	return Config{ID: dependentID, TargetingRules: TargetingRules{
		DefaultValue:               "default",
		DefaultValueID:             "id-of-default",
		Prerequisites:              prerequisites,
		PrerequisitesNotMetValue:   "not-met",
		PrerequisitesNotMetValueID: "id-of-not-met",
	}}
}

func byID(configs ...Config) ConfigsByID {
	configsByID := ConfigsByID{}
	for _, config := range configs {
		configsByID[config.ID] = config
	}
	return configsByID
}

func chainConfigID(position int) string {
	return fmt.Sprintf("chain-%d", position)
}

func chainConfigRequiringTheNext(position int) Config {
	config := configServing(chainConfigID(position), "open")
	config.TargetingRules.Prerequisites = []Prerequisite{prerequisiteOn(chainConfigID(position+1), "is one of", "open")}
	config.TargetingRules.PrerequisitesNotMetValue = "closed"
	return config
}

func chainOfSix() ConfigsByID {
	return byID(
		chainConfigRequiringTheNext(1),
		chainConfigRequiringTheNext(2),
		chainConfigRequiringTheNext(3),
		chainConfigRequiringTheNext(4),
		chainConfigRequiringTheNext(5),
		configServing(chainConfigID(6), "open"),
	)
}

var (
	servedNotMetValue               = ServedValue{Text: "not-met", ValueID: "id-of-not-met", PrerequisiteNotMet: true}
	servedDefaultTargetingRuleValue = ServedValue{Text: "default", ValueID: "id-of-default"}
)

type checkRecordingCondition struct {
	configID         string
	checkedConfigIDs *[]string
}

func (condition checkRecordingCondition) holdsFor(Context, Segments) bool {
	*condition.checkedConfigIDs = append(*condition.checkedConfigIDs, condition.configID)
	return true
}

func configServingAndRecordingItsCheck(id string, value string, checkedConfigIDs *[]string) Config {
	config := configServing(id, "unused")
	config.TargetingRules.Rules = []Rule{valueRule("recorded", new(0), value, checkRecordingCondition{configID: id, checkedConfigIDs: checkedConfigIDs})}
	return config
}

func TestAConfigWithoutPrerequisitesRunsItsRules(t *testing.T) {
	served := Evaluate(dependentOn(), Context{Identifier: "u1"}, nil, byID())

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestIsOneOfIsMetByAListedValue(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "false", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "true"), dependent))

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestIsOneOfIsNotMetByAValueOutsideTheList(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "false"), dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestIsNotOneOfIsMetByAValueOutsideTheList(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is NOT one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "false"), dependent))

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestIsNotOneOfIsNotMetByAListedValue(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is NOT one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "true"), dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestAPrerequisitesOperatorIsReadWithoutRegardToCase(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "IS NOT ONE OF", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "false"), dependent))

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestAPrerequisiteWithAnUnknownOperatorIsNotMet(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "equals", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "true"), dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestAPrerequisiteComparesTheServedValueByExactText(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "pro", " Pro", "10.0"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "Pro"), dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestIsOneOfIsNotMetWhenItsConfigIsNotAmongThoseGiven(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestIsNotOneOfIsNotMetWhenItsConfigIsNotAmongThoseGiven(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is NOT one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestAPrerequisiteIsNotMetWhenNoConfigsAreGiven(t *testing.T) {
	served := Evaluate(dependentOn(prerequisiteOn(gateID, "is one of", "true")), Context{Identifier: "u1"}, nil, nil)

	require.Equal(t, servedNotMetValue, served)
}

func TestIsNotOneOfIsMetWhenThePrerequisiteConfigServesNoValue(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is NOT one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, ""), dependent))

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestIsOneOfIsNotMetWhenThePrerequisiteConfigServesNoValue(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, ""), dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestEveryPrerequisiteHasToBeMet(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"), prerequisiteOn(secondGateID, "is one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "true"), configServing(secondGateID, "false"), dependent))

	require.Equal(t, servedNotMetValue, served)
}

func TestCheckingStopsAtTheFirstPrerequisiteThatIsNotMet(t *testing.T) {
	var checkedConfigIDs []string
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"), prerequisiteOn(secondGateID, "is one of", "true"))
	configsByID := byID(
		configServingAndRecordingItsCheck(gateID, "false", &checkedConfigIDs),
		configServingAndRecordingItsCheck(secondGateID, "true", &checkedConfigIDs),
		dependent,
	)

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, configsByID)

	require.Equal(t, servedNotMetValue, served)
	require.Equal(t, []string{gateID}, checkedConfigIDs)
}

func TestPrerequisitesAreCheckedInListOrder(t *testing.T) {
	var checkedConfigIDs []string
	dependent := dependentOn(prerequisiteOn(secondGateID, "is one of", "true"), prerequisiteOn(gateID, "is one of", "true"))
	configsByID := byID(
		configServingAndRecordingItsCheck(gateID, "true", &checkedConfigIDs),
		configServingAndRecordingItsCheck(secondGateID, "true", &checkedConfigIDs),
		dependent,
	)

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, configsByID)

	require.Equal(t, servedDefaultTargetingRuleValue, served)
	require.Equal(t, []string{secondGateID, gateID}, checkedConfigIDs)
}

func TestTheRulesRunWhenEveryPrerequisiteIsMet(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"), prerequisiteOn(secondGateID, "is one of", "true"))
	dependent.TargetingRules.Rules = []Rule{valueRule("first", new(0), "A", identifierIs("u1"))}

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "true"), configServing(secondGateID, "true"), dependent))

	require.Equal(t, ServedValue{Text: "A", ValueID: "first-value", RuleMatched: true}, served)
}

func TestNoRuleRunsForAContextThatFailsAPrerequisite(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"))
	dependent.TargetingRules.PrerequisitesNotMetVariationID = "variation-control"
	dependent.TargetingRules.Rules = []Rule{percentageRule(share("everyone", 100, "A"))}

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(configServing(gateID, "false"), dependent))

	require.Equal(t, ServedValue{Text: "not-met", ValueID: "id-of-not-met", VariationID: "variation-control", PrerequisiteNotMet: true}, served)
}

func TestTheNotMetValueOfAPrerequisiteConfigIsTheValueCompared(t *testing.T) {
	gate := configServing(gateID, "open")
	gate.TargetingRules.Prerequisites = []Prerequisite{prerequisiteOn(secondGateID, "is one of", "true")}
	gate.TargetingRules.PrerequisitesNotMetValue = "closed"
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "closed"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(gate, configServing(secondGateID, "false"), dependent))

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestTheRulesOfAPrerequisiteConfigAreEvaluatedForTheSameContextAndSegments(t *testing.T) {
	gate := configServing(gateID, "false")
	gate.TargetingRules.Rules = []Rule{valueRule("beta", new(0), "true", SegmentCondition{ID: "c", Operator: "in", SegmentID: "beta"})}
	segments := Segments{"beta": {Groups: [][]AttributeCondition{{identifierIs("u1")}}}}
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, segments, byID(gate, dependent))

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestARolloutSkippedInsideAPrerequisiteConfigDoesNotMarkTheDependentConfig(t *testing.T) {
	gate := configServing(gateID, "true")
	gate.TargetingRules.Rules = []Rule{percentageRule(share("everyone", 100, "false"))}
	dependent := dependentOn(prerequisiteOn(gateID, "is one of", "true"))

	served := Evaluate(dependent, Context{}, nil, byID(gate, dependent))

	require.Equal(t, servedDefaultTargetingRuleValue, served)
}

func TestAChainOfFiveConfigsIsMet(t *testing.T) {
	chain := chainOfSix()

	served := Evaluate(chain[chainConfigID(2)], Context{Identifier: "u1"}, nil, chain)

	require.Equal(t, "open", served.Text)
	require.False(t, served.PrerequisiteNotMet)
}

func TestAChainOfSixConfigsIsNotMet(t *testing.T) {
	chain := chainOfSix()

	served := Evaluate(chain[chainConfigID(1)], Context{Identifier: "u1"}, nil, chain)

	require.Equal(t, "closed", served.Text)
	require.True(t, served.PrerequisiteNotMet)
}

func TestAConfigThatIsItsOwnPrerequisiteServesItsNotMetValue(t *testing.T) {
	dependent := dependentOn(prerequisiteOn(dependentID, "is one of", "default"))

	served := Evaluate(dependent, Context{Identifier: "u1"}, nil, byID(dependent))

	require.Equal(t, servedNotMetValue, served)
}
