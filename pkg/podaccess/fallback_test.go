package podaccess

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNotifierPrintsFallbackWithCarriageReturnWhileRaw(t *testing.T) {
	var out bytes.Buffer
	n := &notifier{w: &out}

	n.fallback(&fallbackError{reason: "environment_not_ready", message: "Redeploy the environment once."})
	n.raw.Store(true)
	n.fallback(&fallbackError{reason: reasonRouteAbsent})

	assert.Equal(t, "Direct access unavailable (environment_not_ready): using the Qovery relay.\n"+
		"Redeploy the environment once.\n"+
		"Direct access unavailable (route_absent): using the Qovery relay.\r\n", out.String())
}

func TestNotifierDropsControlCharactersFromQCore(t *testing.T) {
	var out bytes.Buffer
	n := &notifier{w: &out}

	n.fallback(&fallbackError{reason: "no_pod\x1b[2J", message: "Pick\ra pod\x07."})

	assert.Equal(t, "Direct access unavailable (no_pod[2J): using the Qovery relay.\nPicka pod.\n", out.String())
}
