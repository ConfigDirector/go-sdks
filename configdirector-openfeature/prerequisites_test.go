package configdirectoropenfeature_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	configdirectoropenfeature "github.com/ConfigDirector/go-sdks/configdirector-openfeature"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/isolated"
	"github.com/stretchr/testify/require"
)

const (
	storefrontState = `{"payloadVersion":1,"kind":"full","segments":{},"configs":{
	"new-checkout":{"id":"11111111-1111-4111-8111-111111111111","key":"new-checkout","type":"boolean","variations":[],
		"target":{"defaultValue":"false","defaultValueId":"value-new-checkout-disabled","rules":[
			{"id":"rule-ana","order":0,"type":"conditional","target":"value","value":"true","valueId":"value-new-checkout-enabled","conditions":[
				{"id":"condition-ana","kind":"attribute","attribute":"identifier","operator":"equals","targetType":"text","targetValues":["ana"]}
			]}
		]}},
	"express-pay":{"id":"22222222-2222-4222-8222-222222222222","key":"express-pay","type":"boolean","variations":[],
		"target":{"defaultValue":"true","defaultValueId":"value-express-pay-enabled","rules":[],
			"prerequisites":[{"configId":"11111111-1111-4111-8111-111111111111","operator":"is one of","targetValues":["true"]}],
			"prerequisitesNotMetValue":"false","prerequisitesNotMetValueId":"value-express-pay-not-met"}}
}}`

	newCheckoutForEveryoneUpdate = `{"payloadVersion":1,"kind":"delta","segments":{},"configs":{
	"new-checkout":{"id":"11111111-1111-4111-8111-111111111111","key":"new-checkout","type":"boolean","variations":[],
		"target":{"defaultValue":"true","defaultValueId":"value-new-checkout-enabled","rules":[]}}
}}`
)

var (
	ana  = openfeature.NewEvaluationContext("ana", nil)
	cleo = openfeature.NewEvaluationContext("cleo", nil)
)

func TestAContextThatFailsAPrerequisiteResolvesToTheNotMetValueWithTheDefaultReason(t *testing.T) {
	t.Parallel()
	client := registerProvider(t, startSDKServerServing(t, storefrontState).options())

	details, err := client.BooleanValueDetails(t.Context(), "express-pay", true, cleo)

	require.NoError(t, err)
	require.False(t, details.Value)
	require.Equal(t, openfeature.DefaultReason, details.Reason)
	require.Equal(t, "value-express-pay-not-met", details.Variant)
	require.Empty(t, details.ErrorCode)
}

func TestAContextThatMeetsAPrerequisiteResolvesToTheValueTheTargetingRulesServe(t *testing.T) {
	t.Parallel()
	client := registerProvider(t, startSDKServerServing(t, storefrontState).options())

	details, err := client.BooleanValueDetails(t.Context(), "express-pay", false, ana)

	require.NoError(t, err)
	require.True(t, details.Value)
	require.Equal(t, openfeature.TargetingMatchReason, details.Reason)
	require.Equal(t, "value-express-pay-enabled", details.Variant)
}

func TestAnUpdateThatCarriesOnlyAPrerequisiteConfigAnnouncesItsDependentFlag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, storefrontState)
		options := server.options()
		options.Connection.PollingInterval = time.Minute
		provider, err := configdirectoropenfeature.NewProvider(options)
		require.NoError(t, err)
		api := isolated.NewAPI()
		t.Cleanup(func() { require.NoError(t, api.Shutdown(context.Background())) })
		client := api.NewClient()
		changes := make(chan openfeature.EventDetails, 4)
		recordChanges := func(details openfeature.EventDetails) { changes <- details }
		client.AddHandler(openfeature.ProviderConfigChange, &recordChanges)
		require.NoError(t, api.SetProviderAndWait(t.Context(), provider))
		await(t, changes)
		require.False(t, client.Boolean(t.Context(), "express-pay", true, cleo))

		server.answerTheNextPollWith(newCheckoutForEveryoneUpdate)
		time.Sleep(time.Minute)
		synctest.Wait()

		require.Len(t, changes, 1)
		require.Equal(t, []string{"express-pay", "new-checkout"}, (<-changes).FlagChanges)
		require.True(t, client.Boolean(t.Context(), "express-pay", false, cleo))
	})
}
