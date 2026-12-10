package telemetry

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValueIDMatchesTheOtherSDKsForHello(t *testing.T) {
	t.Parallel()
	require.Equal(t, "2jbLiz7aDmQcrA8EuwSGIV", ValueIDFor("hello"))
}

func TestValueIDMatchesTheOtherSDKsForWorld(t *testing.T) {
	t.Parallel()
	require.Equal(t, "510G6Y2s0lTVeSansn7khQ", ValueIDFor("world"))
}

func TestValueIDMatchesTheOtherSDKsForANumber(t *testing.T) {
	t.Parallel()
	require.Equal(t, "4MWzvhfJy9K7HJY1IKHSl4", ValueIDFor("42"))
}

func TestValueIDMatchesTheOtherSDKsForTheEmptyString(t *testing.T) {
	t.Parallel()
	require.Equal(t, "1iyAr03mEvQQNyxDk93bYY", ValueIDFor(""))
}

func TestValueIDIsZeroPaddedToTwentyTwoCharacters(t *testing.T) {
	t.Parallel()
	require.Equal(t, "00HUUtJk9SMpCPnacn8dmj", ValueIDFor("value-815"))
}

func TestValueIDUsesOnlyBase62Characters(t *testing.T) {
	t.Parallel()
	require.Regexp(t, "^[0-9A-Za-z]{22}$", ValueIDFor("unicode ☂ café"))
}

func TestValueIDHashesTheUTF8Encoding(t *testing.T) {
	t.Parallel()
	require.NotEqual(t, ValueIDFor("cafe"), ValueIDFor("café"))
}
