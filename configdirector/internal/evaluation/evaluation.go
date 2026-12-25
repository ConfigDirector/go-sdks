// Package evaluation serves a config's value for a context by its targeting rules, following the
// targeting rules contract every ConfigDirector SDK implements.
package evaluation

import (
	"cmp"
	"math"
	"slices"
)

// RuleKind is how a targeting rule decides whether it applies.
type RuleKind string

const (
	// RuleKindConditional is a rule that applies when every one of its conditions holds.
	RuleKindConditional RuleKind = "conditional"

	// RuleKindPercentage is a rule that applies to the share of contexts its percentages name.
	RuleKindPercentage RuleKind = "percentage"
)

// RuleTarget is what a conditional rule serves once it applies.
type RuleTarget string

const (
	// RuleTargetValue serves the rule's own value.
	RuleTargetValue RuleTarget = "value"

	// RuleTargetPercentage serves the value of the percentage rollout's share the context falls in.
	RuleTargetPercentage RuleTarget = "percentage"
)

// Percentage is one share of a percentage rollout: the portion of contexts it covers and the
// value it serves them.
type Percentage struct {
	ID          string
	Percentage  float64
	Value       string
	ValueID     string
	VariationID string
}

// Rule is one targeting rule of a config, as the SDK server sends it.
type Rule struct {
	ID          string
	Order       *int
	Kind        RuleKind
	Target      RuleTarget
	Value       string
	ValueID     string
	VariationID string
	Conditions  []Condition
	Percentages []Percentage
}

// TargetingRules are a config's rules, the default targeting rule value served when none applies,
// and the prerequisites checked before them with the value served when one is not met.
type TargetingRules struct {
	DefaultValue                   string
	DefaultValueID                 string
	DefaultVariationID             string
	Rules                          []Rule
	Prerequisites                  []Prerequisite
	PrerequisitesNotMetValue       string
	PrerequisitesNotMetValueID     string
	PrerequisitesNotMetVariationID string
}

// Config is a config as the evaluator sees it: its id, which seeds percentage rollouts, and its
// targeting rules.
type Config struct {
	ID             string
	TargetingRules TargetingRules
}

// ServedValue is the value the targeting rules served, as text, and whether a rule served it
// rather than the default targeting rule value or the not-met value.
type ServedValue struct {
	Text                       string
	ValueID                    string
	VariationID                string
	RuleID                     string
	ShareID                    string
	RuleMatched                bool
	RolloutSkippedNoIdentifier bool
	PrerequisiteNotMet         bool
}

// Evaluate serves config's value for context: the value of the first rule in evaluation order
// that applies, or the default targeting rule value. A percentage rollout reached by a context
// without an identifier does not apply, like a conditional rule whose conditions fail, and the
// rules after it are tried; the default targeting rule value then says a rollout was skipped
// when no later rule applied. A segment condition is looked up in segments.
//
// The config's prerequisites are checked in list order before any rule, each by evaluating the
// config it names, found in configsByID, for the same context and comparing the value served by
// exact text. At the first one that is not met the not-met value is served and no rule runs. A
// prerequisite is also not met when configsByID does not hold its config, and when checking it
// would evaluate a sixth config of a chain that starts at config.
func Evaluate(config Config, context Context, segments Segments, configsByID ConfigsByID) ServedValue {
	return config.serveAtChainPosition(firstChainPosition, context, segments, configsByID)
}

func (config Config) serveAtChainPosition(chainPosition int, context Context, segments Segments, configsByID ConfigsByID) ServedValue {
	for _, prerequisite := range config.TargetingRules.Prerequisites {
		if !prerequisite.isMet(chainPosition, context, segments, configsByID) {
			return config.TargetingRules.notMetValue()
		}
	}
	return config.serveFromRules(context, segments)
}

func (config Config) serveFromRules(context Context, segments Segments) ServedValue {
	aRolloutWasSkipped := false
	for _, rule := range inEvaluationOrder(config.TargetingRules.Rules) {
		servedValue, outcome := rule.serve(config.ID, context, segments)
		switch outcome {
		case ruleServedAValue:
			return servedValue
		case ruleSkippedARollout:
			aRolloutWasSkipped = true
		case ruleNotMatched:
		}
	}
	defaultTargetingRuleValue := config.TargetingRules.defaultTargetingRuleValue()
	defaultTargetingRuleValue.RolloutSkippedNoIdentifier = aRolloutWasSkipped
	return defaultTargetingRuleValue
}

func (targetingRules TargetingRules) defaultTargetingRuleValue() ServedValue {
	return ServedValue{
		Text:        targetingRules.DefaultValue,
		ValueID:     targetingRules.DefaultValueID,
		VariationID: targetingRules.DefaultVariationID,
	}
}

func (targetingRules TargetingRules) notMetValue() ServedValue {
	return ServedValue{
		Text:               targetingRules.PrerequisitesNotMetValue,
		ValueID:            targetingRules.PrerequisitesNotMetValueID,
		VariationID:        targetingRules.PrerequisitesNotMetVariationID,
		PrerequisiteNotMet: true,
	}
}

type ruleOutcome int

const (
	ruleNotMatched ruleOutcome = iota
	ruleServedAValue
	ruleSkippedARollout
)

func inEvaluationOrder(rules []Rule) []Rule {
	if slices.IsSortedFunc(rules, byOrder) {
		return rules
	}
	ordered := slices.Clone(rules)
	slices.SortStableFunc(ordered, byOrder)
	return ordered
}

func byOrder(left Rule, right Rule) int {
	return cmp.Compare(left.orderOrLast(), right.orderOrLast())
}

func (rule Rule) orderOrLast() int {
	if rule.Order == nil {
		return math.MaxInt
	}
	return *rule.Order
}

func (rule Rule) serve(configID string, context Context, segments Segments) (ServedValue, ruleOutcome) {
	switch rule.Kind {
	case RuleKindPercentage:
		return rule.serveFromRollout(configID, context)
	case RuleKindConditional:
		if !rule.conditionsHold(context, segments) {
			return ServedValue{}, ruleNotMatched
		}
		switch rule.Target {
		case RuleTargetValue:
			return ServedValue{Text: rule.Value, ValueID: rule.ValueID, VariationID: rule.VariationID, RuleMatched: true}, ruleServedAValue
		case RuleTargetPercentage:
			return rule.serveFromRollout(configID, context)
		default:
			return ServedValue{}, ruleNotMatched
		}
	default:
		return ServedValue{}, ruleNotMatched
	}
}

func (rule Rule) conditionsHold(context Context, segments Segments) bool {
	for _, condition := range rule.Conditions {
		if !condition.holdsFor(context, segments) {
			return false
		}
	}
	return true
}

func (rule Rule) serveFromRollout(configID string, context Context) (ServedValue, ruleOutcome) {
	if rule.Percentages == nil {
		return ServedValue{}, ruleNotMatched
	}
	if context.Identifier == "" {
		return ServedValue{}, ruleSkippedARollout
	}
	share, found := shareFor(rule.Percentages, hashedPercentage(configID, context))
	if !found {
		return ServedValue{}, ruleNotMatched
	}
	return ServedValue{
		Text:        share.Value,
		ValueID:     share.ValueID,
		VariationID: share.VariationID,
		RuleID:      rule.ID,
		ShareID:     share.ID,
		RuleMatched: true,
	}, ruleServedAValue
}
