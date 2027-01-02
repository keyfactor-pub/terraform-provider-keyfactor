package keyfactor

// Regression tests for keyfactor_certificate_authority schedules that are not Interval schedules.
//
// Command represents each of a CA's three schedules (full scan, incremental scan, threshold check) as one of
// several variants: Interval, Daily, Weekly, Monthly, ExactlyOnce or Immediate. The provider models Interval
// only (full_scan_interval_minutes, incremental_scan_interval_minutes, threshold_check_interval_minutes).
//
// The bug: a schedule of any other variant was read as "no schedule" (null), and an update then omitted it
// from the PUT. PUT /CertificateAuthority replaces the whole CA, so Command cleared the schedule. The three
// *_interval_minutes attributes are Optional+Computed with tfsdk.UseStateForUnknown, which does nothing when
// the prior state is null in this framework version, so the plan held them as unknown and buildCARequest
// (which sends only known values) dropped them. Any apply after an import, or after a schedule was set outside
// Terraform, therefore wiped the schedules, even an apply that changed an unrelated attribute.
//
// The fix reads the CA again right before the PUT and, for every schedule whose *_interval_minutes the
// configuration does not set, sends the schedule Command holds, unchanged. An attribute that is set still
// replaces whatever Command holds. A refresh warns that Command holds a schedule Terraform does not manage.
// Delete's clear-the-schedules-then-retry fallback restores the schedules Command held, whatever their variant,
// when the retried delete is refused.
//
// Every test goes through the real framework server against a fake Command whose PUT replaces the schedules
// (see resource_keyfactor_certificate_authority_protocol_unit_test.go).

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// caScheduleShape is one schedule as Command returns it (get) and as the provider sends it back (put). They
// differ only where the SDK re-serializes: day names become numbers and explicit nulls disappear.
type caScheduleShape struct {
	name    string
	variant string // the variant name used in warnings
	get     string
	put     string
}

var caScheduleShapes = []caScheduleShape{
	{
		name: "Daily", variant: "Daily",
		get: `{"Daily":{"Time":"2023-01-01T02:30:00Z"}}`,
		put: `{"Daily":{"Time":"2023-01-01T02:30:00Z"}}`,
	},
	{
		// Command is not consistent about whether the other variants are present as explicit nulls.
		name: "Daily with null siblings", variant: "Daily",
		get: `{"Immediate":null,"Interval":null,"Daily":{"Time":"2023-01-01T02:30:00Z"},"Weekly":null,"Monthly":null,"ExactlyOnce":null}`,
		put: `{"Daily":{"Time":"2023-01-01T02:30:00Z"}}`,
	},
	{
		// Command returns the days of a weekly schedule by name; the provider sends them as numbers.
		name: "Weekly", variant: "Weekly",
		get: `{"Weekly":{"Days":["Monday","Thursday"],"Time":"2023-01-01T03:15:00Z"}}`,
		put: `{"Weekly":{"Days":[1,4],"Time":"2023-01-01T03:15:00Z"}}`,
	},
	{
		name: "Monthly", variant: "Monthly",
		get: `{"Monthly":{"Day":15,"Time":"2023-01-01T04:45:00Z"}}`,
		put: `{"Monthly":{"Day":15,"Time":"2023-01-01T04:45:00Z"}}`,
	},
	{
		name: "ExactlyOnce", variant: "ExactlyOnce",
		get: `{"ExactlyOnce":{"Time":"2031-06-01T05:00:00Z"}}`,
		put: `{"ExactlyOnce":{"Time":"2031-06-01T05:00:00Z"}}`,
	},
	{
		name: "Immediate", variant: "Immediate",
		get: `{"Immediate":true}`,
		put: `{"Immediate":true}`,
	},
}

const (
	intervalAttrFull      = "full_scan_interval_minutes"
	intervalAttrIncrement = "incremental_scan_interval_minutes"
	intervalAttrThreshold = "threshold_check_interval_minutes"
)

var caScheduleAttrs = map[string]string{
	"FullScan":        intervalAttrFull,
	"IncrementalScan": intervalAttrIncrement,
	"ThresholdCheck":  intervalAttrThreshold,
}

func intervalJSON(minutes int) string { return fmt.Sprintf(`{"Interval":{"Minutes":%d}}`, minutes) }

// holdAll makes Command hold the same schedule under all three keys.
func holdAll(f *fakeCommandCA, schedule string) {
	for _, k := range caScheduleKeys {
		f.hold(k, schedule)
	}
}

// requireHeld fails unless Command holds, under key, the schedule given as JSON ("" for none).
func requireHeld(t *testing.T, f *fakeCommandCA, key, want string) {
	t.Helper()
	got := f.held(key)
	if want == "" {
		require.Nil(t, got, "Command must hold no %s schedule", key)
		return
	}
	var w interface{}
	require.NoError(t, json.Unmarshal([]byte(want), &w))
	require.Equal(t, w, got, "the %s schedule Command holds", key)
}

// requireSent fails unless the PUT body carries, under key, the schedule given as JSON ("" for none).
func requireSent(t *testing.T, body map[string]json.RawMessage, key, want string) {
	t.Helper()
	got, ok := body[key]
	if want == "" {
		require.False(t, ok && string(got) != "null", "the PUT must not carry %s, but carries %s", key, string(got))
		return
	}
	require.True(t, ok, "the PUT carries no %s, so Command clears it", key)
	requireDecodedJSONEqual(t, want, got, "PUT "+key)
}

func intervalAttr(t *testing.T, h *caProtocol, state tftypes.Value, attr string) tftypes.Value {
	t.Helper()
	return h.attrs(state)[attr]
}

func requireNullInterval(t *testing.T, h *caProtocol, state tftypes.Value, attr string) {
	t.Helper()
	v := intervalAttr(t, h, state, attr)
	require.True(t, v.IsKnown() && v.IsNull(), "%s must be null, got %s", attr, v)
}

func requireInterval(t *testing.T, h *caProtocol, state tftypes.Value, attr string, minutes int64) {
	t.Helper()
	v := intervalAttr(t, h, state, attr)
	require.True(t, v.IsKnown() && !v.IsNull(), "%s must hold %d, got %s", attr, minutes, v)
	var got int64
	var f big.Float
	require.NoError(t, v.As(&f))
	got, _ = f.Int64()
	require.Equal(t, minutes, got, attr)
}

func requireNoErrors(t *testing.T, diags []*tfprotov6.Diagnostic) {
	t.Helper()
	require.Empty(t, caDiagText(diags, tfprotov6.DiagnosticSeverityError), "unexpected errors")
}

// ---------------------------------------------------------------------------
// Update
// ---------------------------------------------------------------------------

// The reported bug: a schedule that is not an Interval schedule survives an update that changes something else.
func TestUnitCAUpdatePreservesSchedulesThatAreNotIntervals(t *testing.T) {
	for _, shape := range caScheduleShapes {
		t.Run(shape.name, func(t *testing.T) {
			fake := newFakeCommandCA(t)
			holdAll(fake, shape.get)
			h := newCAProtocol(t, fake)
			prior := h.managed("7")

			// The premise: the schedule reads as null, and the plan holds the attributes as unknown (the
			// prior value is null, so tfsdk.UseStateForUnknown cannot carry anything).
			for _, attr := range caScheduleAttrs {
				requireNullInterval(t, h, prior, attr)
			}
			cfg := h.config(minimalCAConfig(5))
			planned := h.plan(prior, cfg)
			for _, attr := range caScheduleAttrs {
				require.False(t, h.attrs(planned)[attr].IsKnown(), "%s is unknown in the plan", attr)
			}

			applied, diags := h.apply(prior, planned, cfg)

			requireNoErrors(t, diags)
			requireAppliedMatchesPlan(t, h, planned, applied)
			puts := fake.putBodies()
			require.Len(t, puts, 1)
			for key := range caScheduleAttrs {
				requireSent(t, puts[0].body, key, shape.put)
				requireHeld(t, fake, key, shape.put)
			}
			for _, attr := range caScheduleAttrs {
				requireNullInterval(t, h, applied, attr)
			}
		})
	}
}

// Each of the three schedules is judged on its own.
func TestUnitCAUpdatePreservesEachScheduleIndependently(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", caScheduleShapes[0].get) // Daily
	fake.hold("IncrementalScan", intervalJSON(30)) // modeled
	fake.hold("ThresholdCheck", "")                // none
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	requireNullInterval(t, h, prior, intervalAttrFull)
	requireInterval(t, h, prior, intervalAttrIncrement, 30)
	requireNullInterval(t, h, prior, intervalAttrThreshold)

	_, applied, diags := h.update(prior, h.config(minimalCAConfig(5)))

	requireNoErrors(t, diags)
	puts := fake.putBodies()
	require.Len(t, puts, 1)
	requireSent(t, puts[0].body, "FullScan", caScheduleShapes[0].put)
	requireSent(t, puts[0].body, "IncrementalScan", intervalJSON(30))
	requireSent(t, puts[0].body, "ThresholdCheck", "")
	requireInterval(t, h, applied, intervalAttrIncrement, 30)
}

// An *_interval_minutes that the configuration sets is the one place the provider replaces a schedule of
// another kind; the schedules it does not set are still preserved, and the replacement is announced.
func TestUnitCAUpdateIntervalAttributeReplacesAScheduleOfAnotherKind(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", caScheduleShapes[0].get)        // Daily
	fake.hold("IncrementalScan", caScheduleShapes[2].get) // Weekly
	fake.hold("ThresholdCheck", caScheduleShapes[3].get)  // Monthly
	h := newCAProtocol(t, fake)
	prior := h.managed("7")

	cfgModel := minimalCAConfig(5)
	cfgModel.FullScanIntervalMinutes.Null, cfgModel.FullScanIntervalMinutes.Value = false, 60
	planned, applied, diags := h.update(prior, h.config(cfgModel))

	requireNoErrors(t, diags)
	requireAppliedMatchesPlan(t, h, planned, applied)
	puts := fake.putBodies()
	require.Len(t, puts, 1)
	requireSent(t, puts[0].body, "FullScan", intervalJSON(60))
	requireSent(t, puts[0].body, "IncrementalScan", caScheduleShapes[2].put)
	requireSent(t, puts[0].body, "ThresholdCheck", caScheduleShapes[3].put)
	requireInterval(t, h, applied, intervalAttrFull, 60)
	requireNullInterval(t, h, applied, intervalAttrIncrement)

	warn := caDiagText(diags, tfprotov6.DiagnosticSeverityWarning)
	assert.Contains(t, warn, "Daily", "the replaced schedule is named")
	assert.Contains(t, warn, intervalAttrFull)
	assert.NotContains(t, warn, "Weekly", "a preserved schedule is not reported as replaced")
}

// Interval schedules keep working as they did: carried from state when the attribute is left out of the
// configuration (removing the attribute does not clear the schedule), replaced when the attribute changes.
func TestUnitCAUpdateKeepsAndChangesIntervalSchedules(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", intervalJSON(60))
	fake.hold("IncrementalScan", intervalJSON(30))
	fake.hold("ThresholdCheck", intervalJSON(15))
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	requireInterval(t, h, prior, intervalAttrFull, 60)

	// The attributes are left out of the configuration.
	planned, applied, diags := h.update(prior, h.config(minimalCAConfig(5)))
	requireNoErrors(t, diags)
	requireAppliedMatchesPlan(t, h, planned, applied)
	puts := fake.putBodies()
	require.Len(t, puts, 1)
	requireSent(t, puts[0].body, "FullScan", intervalJSON(60))
	requireSent(t, puts[0].body, "IncrementalScan", intervalJSON(30))
	requireSent(t, puts[0].body, "ThresholdCheck", intervalJSON(15))
	assert.Empty(t, caDiagText(diags, tfprotov6.DiagnosticSeverityWarning), "nothing was replaced")

	// One of them is changed.
	cfgModel := minimalCAConfig(5)
	cfgModel.IncrementalScanIntervalMinutes.Null, cfgModel.IncrementalScanIntervalMinutes.Value = false, 120
	planned, applied, diags = h.update(applied, h.config(cfgModel))
	requireNoErrors(t, diags)
	requireAppliedMatchesPlan(t, h, planned, applied)
	puts = fake.putBodies()
	require.Len(t, puts, 2)
	requireSent(t, puts[1].body, "FullScan", intervalJSON(60))
	requireSent(t, puts[1].body, "IncrementalScan", intervalJSON(120))
	requireSent(t, puts[1].body, "ThresholdCheck", intervalJSON(15))
}

func TestUnitCAUpdateWithNoScheduleSendsNone(t *testing.T) {
	fake := newFakeCommandCA(t)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")

	_, _, diags := h.update(prior, h.config(minimalCAConfig(5)))

	requireNoErrors(t, diags)
	puts := fake.putBodies()
	require.Len(t, puts, 1)
	for key := range caScheduleAttrs {
		requireSent(t, puts[0].body, key, "")
	}
}

// A schedule that Command acquired after the last refresh is read again by the update itself: the plan was
// made from state, which cannot know about it.
func TestUnitCAUpdateKeepsAScheduleSetAfterTheLastRefresh(t *testing.T) {
	t.Run("an Interval schedule where state has none", func(t *testing.T) {
		fake := newFakeCommandCA(t)
		h := newCAProtocol(t, fake)
		prior := h.managed("7")
		fake.hold("FullScan", intervalJSON(15)) // set outside Terraform after the refresh

		planned, applied, diags := h.update(prior, h.config(minimalCAConfig(5)))

		requireNoErrors(t, diags)
		requireAppliedMatchesPlan(t, h, planned, applied)
		puts := fake.putBodies()
		require.Len(t, puts, 1)
		requireSent(t, puts[0].body, "FullScan", intervalJSON(15))
		requireInterval(t, h, applied, intervalAttrFull, 15)
	})
	t.Run("a Daily schedule where state holds an Interval one", func(t *testing.T) {
		fake := newFakeCommandCA(t)
		fake.hold("FullScan", intervalJSON(60))
		h := newCAProtocol(t, fake)
		prior := h.managed("7")
		fake.hold("FullScan", caScheduleShapes[0].get) // changed outside Terraform after the refresh

		_, _, diags := h.update(prior, h.config(minimalCAConfig(5)))

		// The plan promised the interval from state, so Terraform will report an inconsistent result for
		// this one apply (the next refresh settles it): the accepted price of not clearing a schedule
		// Terraform cannot represent. What matters is that the schedule is still there.
		requireNoErrors(t, diags)
		requireHeld(t, fake, "FullScan", caScheduleShapes[0].put)
	})
}

// The guard needs the current schedules; without them the update would be a blind PUT, the very thing that
// clears a schedule. It stops instead, before sending anything.
func TestUnitCAUpdateStopsWhenTheCurrentSchedulesCannotBeRead(t *testing.T) {
	fake := newFakeCommandCA(t)
	holdAll(fake, caScheduleShapes[0].get)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	fake.failGets(500)

	_, _, diags := h.update(prior, h.config(minimalCAConfig(5)))

	errs := caDiagText(diags, tfprotov6.DiagnosticSeverityError)
	require.NotEmpty(t, errs, "an update that cannot read the CA must fail")
	assert.Contains(t, errs, "before update")
	assert.Empty(t, fake.putBodies(), "nothing may be sent when the schedules could not be read")
	requireHeld(t, fake, "FullScan", caScheduleShapes[0].put)
}

// ---------------------------------------------------------------------------
// Read and ImportState warnings
// ---------------------------------------------------------------------------

func TestUnitCAReadWarnsAboutSchedulesTerraformDoesNotManage(t *testing.T) {
	for _, shape := range caScheduleShapes {
		t.Run(shape.name, func(t *testing.T) {
			fake := newFakeCommandCA(t)
			fake.hold("IncrementalScan", shape.get)
			h := newCAProtocol(t, fake)
			prior := h.managed("7")

			state, diags := h.read(prior)

			requireNoErrors(t, diags)
			warn := caDiagText(diags, tfprotov6.DiagnosticSeverityWarning)
			require.NotEmpty(t, warn, "Terraform must say that Command holds a schedule it does not manage")
			assert.Contains(t, warn, shape.variant)
			assert.Contains(t, warn, intervalAttrIncrement)
			assert.Contains(t, warn, "Test-CA")
			assert.NotContains(t, warn, intervalAttrFull, "only the schedule Command holds is named")
			assert.NotContains(t, warn, intervalAttrThreshold)
			requireNullInterval(t, h, state, intervalAttrIncrement)
		})
	}
}

func TestUnitCAReadDoesNotWarnWithoutAnUnmanagedSchedule(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", intervalJSON(60))
	fake.hold("IncrementalScan", `{"Interval":null}`)  // nothing usable
	fake.hold("ThresholdCheck", `{"Immediate":false}`) // not scheduled
	h := newCAProtocol(t, fake)
	prior := h.managed("7")

	_, diags := h.read(prior)

	requireNoErrors(t, diags)
	assert.Empty(t, caDiagText(diags, tfprotov6.DiagnosticSeverityWarning))
}

func TestUnitCAReadNamesEveryUnmanagedSchedule(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", caScheduleShapes[0].get)
	fake.hold("IncrementalScan", intervalJSON(30))
	fake.hold("ThresholdCheck", caScheduleShapes[2].get)
	h := newCAProtocol(t, fake)

	_, diags := h.read(h.managed("7"))

	warn := caDiagText(diags, tfprotov6.DiagnosticSeverityWarning)
	assert.Contains(t, warn, intervalAttrFull)
	assert.Contains(t, warn, intervalAttrThreshold)
	assert.Contains(t, warn, "Weekly")
	assert.NotContains(t, warn, intervalAttrIncrement, "an Interval schedule is managed")
	assert.Equal(t, 1, strings.Count(warn, "Certificate authority"), "one warning for the whole CA, not one per schedule")
}

func TestUnitCAImportStateWarnsAboutSchedulesTerraformDoesNotManage(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", caScheduleShapes[0].get)
	h := newCAProtocol(t, fake)

	state, diags := h.importState("7")

	requireNoErrors(t, diags)
	warn := caDiagText(diags, tfprotov6.DiagnosticSeverityWarning)
	assert.Contains(t, warn, "Daily")
	assert.Contains(t, warn, intervalAttrFull)
	requireNullInterval(t, h, state, intervalAttrFull)
}

// ---------------------------------------------------------------------------
// Delete
// ---------------------------------------------------------------------------

const taskSchedulerRefusal = `{"Message":"The CA has a periodic task registered in the Windows Task Scheduler"}`

// The fallback clears every schedule so the delete can go through. When the retried delete is refused it puts
// back what Command held, whatever the variant: before the fix it rebuilt only the Interval schedules from
// state, so a Daily/Weekly/... schedule was lost by a delete that did not even happen.
func TestUnitCADeleteRestoresTheSchedulesCommandHeldWhenTheRetryIsRefused(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", intervalJSON(60))
	fake.hold("IncrementalScan", caScheduleShapes[0].get) // Daily
	fake.hold("ThresholdCheck", caScheduleShapes[2].get)  // Weekly
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	fake.queueDeletes(
		caDeleteReply{status: 400, body: taskSchedulerRefusal},
		caDeleteReply{status: 400, body: `{"Message":"The CA still has certificates"}`},
	)
	before := len(fake.eventLog())

	diags := h.destroy(prior)

	require.Contains(t, caDiagText(diags, tfprotov6.DiagnosticSeverityError), "Error deleting certificate authority")
	assert.Equal(t, []string{"DELETE", "GET", "PUT", "DELETE", "PUT"}, fake.eventLog()[before:],
		"delete refused, current schedules read, schedules cleared, delete refused again, schedules restored")
	puts := fake.putBodies()
	require.Len(t, puts, 2)
	for key := range caScheduleAttrs {
		requireSent(t, puts[0].body, key, "") // cleared
	}
	requireSent(t, puts[1].body, "FullScan", intervalJSON(60))
	requireSent(t, puts[1].body, "IncrementalScan", caScheduleShapes[0].put)
	requireSent(t, puts[1].body, "ThresholdCheck", caScheduleShapes[2].put)
	requireHeld(t, fake, "FullScan", intervalJSON(60))
	requireHeld(t, fake, "IncrementalScan", caScheduleShapes[0].put)
	requireHeld(t, fake, "ThresholdCheck", caScheduleShapes[2].put)
}

func TestUnitCADeleteFallbackStillClearsTheSchedulesAndDeletes(t *testing.T) {
	fake := newFakeCommandCA(t)
	fake.hold("FullScan", intervalJSON(60))
	fake.hold("IncrementalScan", caScheduleShapes[0].get)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	fake.queueDeletes(caDeleteReply{status: 400, body: taskSchedulerRefusal})

	diags := h.destroy(prior)

	requireNoErrors(t, diags)
	puts := fake.putBodies()
	require.Len(t, puts, 1, "the schedules are cleared once and not restored after a successful delete")
	assert.True(t, puts[0].forceSave, "the clearing PUT is a force save")
	for key := range caScheduleAttrs {
		requireSent(t, puts[0].body, key, "")
		requireHeld(t, fake, key, "")
	}
}

func TestUnitCADeleteFallbackStopsWhenTheSchedulesCannotBeRead(t *testing.T) {
	fake := newFakeCommandCA(t)
	holdAll(fake, caScheduleShapes[0].get)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	fake.queueDeletes(caDeleteReply{status: 400, body: taskSchedulerRefusal})
	fake.failGets(500)

	diags := h.destroy(prior)

	errs := caDiagText(diags, tfprotov6.DiagnosticSeverityError)
	require.NotEmpty(t, errs)
	assert.Contains(t, errs, "before clearing")
	assert.Empty(t, fake.putBodies(), "the schedules must not be cleared when they could not be recorded for a restore")
	requireHeld(t, fake, "FullScan", caScheduleShapes[0].put)
}

func TestUnitCADeleteWithoutATaskSchedulerRefusalNeverTouchesSchedules(t *testing.T) {
	fake := newFakeCommandCA(t)
	holdAll(fake, caScheduleShapes[0].get)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	fake.queueDeletes(caDeleteReply{status: 400, body: `{"Message":"The CA has associated certificates"}`})

	diags := h.destroy(prior)

	require.NotEmpty(t, caDiagText(diags, tfprotov6.DiagnosticSeverityError))
	assert.Empty(t, fake.putBodies())
	requireHeld(t, fake, "FullScan", caScheduleShapes[0].put)
}
