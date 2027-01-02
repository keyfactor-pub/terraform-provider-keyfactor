package keyfactor

// Regression tests for the keyfactor_certificate owner_role_name perpetual diff (lab-confirmed on Command
// 25.5.1 and 26.2.2).
//
// owner_role_name was a plain Optional attribute whose Read always surfaced the server's owner. So whenever the
// server held an owner and the config did not declare owner_role_name (it was removed from config, the owner
// was set out of band, Command assigned a default owner at enrollment, or the certificate was imported) every
// plan showed `- owner_role_name = "Administrator" -> null`. Apply never converged: Update sent nothing (an
// undeclared owner is never cleared, see certificateOwnerRoleChanged) and the next refresh wrote the owner back.
// `plan -refresh=false` was empty, which is what pinned the cause on the Read/schema pair rather than on Update.
//
// The fix makes owner_role_name Optional+Computed with useStateOrNullModifier, so an undeclared owner is kept
// from state and a declared one is still compared against the server.
//
// The plan tests go through the real framework server (providerserver, PlanResourceChange) with a proposed new
// state computed the way Terraform core does it (a Computed attribute with a null config keeps its prior
// value), so they exercise the schema flags and the plan modifiers together, not either one in isolation.

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ownerTestServerOwner = "Administrator"

// certificatePlan is the outcome of one PlanResourceChange call for keyfactor_certificate.
type certificatePlan struct {
	prior, proposed, planned tftypes.Value
}

// ownerOf reads owner_role_name out of an object value.
func ownerOf(t *testing.T, v tftypes.Value) types.String {
	t.Helper()
	var attrs map[string]tftypes.Value
	require.NoError(t, v.As(&attrs))
	o, ok := attrs["owner_role_name"]
	require.True(t, ok, "owner_role_name is part of the object")
	switch {
	case !o.IsKnown():
		return types.String{Unknown: true}
	case o.IsNull():
		return types.String{Null: true}
	}
	var s string
	require.NoError(t, o.As(&s))
	return types.String{Value: s}
}

// planCertificate runs the keyfactor_certificate PlanResourceChange through the real framework server. prior is
// nil for a create. The config is the prior state's configurable attributes (a create uses a minimal PEM
// certificate) with owner_role_name set to configOwner and mutate applied; Computed-only attributes are null in
// the config, as they always are.
func planCertificate(
	t *testing.T, prior *CommandCertificate, configOwner types.String, mutate func(*CommandCertificate),
) certificatePlan {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)
	typ := schema.TerraformType(ctx).(tftypes.Object)

	priorVal := tftypes.NewValue(typ, nil)
	cfg := certResourceState("PEM", "", "")
	if prior != nil {
		priorVal = stateWith(t, schema, *prior).Raw
		cfg = *prior
	}
	cfg.OwnerRoleName = configOwner
	if mutate != nil {
		mutate(&cfg)
	}

	var cfgAttrs map[string]tftypes.Value
	require.NoError(t, stateWith(t, schema, cfg).Raw.As(&cfgAttrs))
	var priorAttrs map[string]tftypes.Value
	if prior != nil {
		require.NoError(t, priorVal.As(&priorAttrs))
	}
	config := map[string]tftypes.Value{}
	proposed := map[string]tftypes.Value{}
	for name, a := range schema.Attributes {
		cv := cfgAttrs[name]
		if a.Computed && !a.Optional {
			cv = tftypes.NewValue(cv.Type(), nil) // a Computed-only attribute cannot be set in config
		}
		config[name] = cv
		if a.Computed && cv.IsNull() {
			// What Terraform core's ProposedNew does: a Computed attribute that the config leaves null keeps
			// its prior value (null on a create).
			if prior != nil {
				proposed[name] = priorAttrs[name]
			} else {
				proposed[name] = cv
			}
			continue
		}
		proposed[name] = cv
	}
	configVal, proposedVal := tftypes.NewValue(typ, config), tftypes.NewValue(typ, proposed)

	server, err := providerserver.NewProtocol6WithError(New())()
	require.NoError(t, err)
	dyn := func(v tftypes.Value) *tfprotov6.DynamicValue {
		dv, err := tfprotov6.NewDynamicValue(typ, v)
		require.NoError(t, err)
		return &dv
	}
	resp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "keyfactor_certificate",
		PriorState:       dyn(priorVal),
		ProposedNewState: dyn(proposedVal),
		Config:           dyn(configVal),
	})
	require.NoError(t, err)
	for _, dg := range resp.Diagnostics {
		require.NotEqual(t, tfprotov6.DiagnosticSeverityError, dg.Severity, "%s: %s", dg.Summary, dg.Detail)
	}
	planned, err := resp.PlannedState.Unmarshal(typ)
	require.NoError(t, err)
	return certificatePlan{prior: priorVal, proposed: proposedVal, planned: planned}
}

// requireNoChange fails unless the plan leaves the whole resource as it was in state.
func (p certificatePlan) requireNoChange(t *testing.T) {
	t.Helper()
	if p.planned.Equal(p.prior) {
		return
	}
	diffs, err := p.planned.Diff(p.prior)
	require.NoError(t, err)
	names := make([]string, 0, len(diffs))
	for _, df := range diffs {
		names = append(names, df.Path.String()+": "+df.Value1.String()+" vs "+df.Value2.String())
	}
	t.Fatalf("expected an empty plan, but the plan changes %v", names)
}

// serverOwner makes the fake Command report the certificate's owner.
func serverOwner(owner string) func(*api.GetCertificateResponse) {
	return func(r *api.GetCertificateResponse) { r.OwnerRoleName = owner }
}

// refreshed runs Read against a fake Command that holds owner on the certificate.
func refreshed(t *testing.T, owner string, prior CommandCertificate) CommandCertificate {
	t.Helper()
	f := newFakeCertLookupCommand(t)
	f.adjustGet = serverOwner(owner)
	resp, out := f.readResource(t, prior)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	return out
}

func TestUnitCertificateOwnerRoleName_SchemaIsOptionalComputedWithStateModifier(t *testing.T) {
	schema, d := resourceCommandCertificateType{}.GetSchema(context.Background())
	require.False(t, d.HasError(), "%v", d)

	a := schema.Attributes["owner_role_name"]
	assert.True(t, a.Optional, "owner_role_name stays configurable")
	assert.True(t, a.Computed, "owner_role_name is Computed: Read reports the owner the server holds when config does not declare one")
	require.Len(t, a.PlanModifiers, 1)
	_, ok := a.PlanModifiers[0].(useStateOrNullModifier)
	assert.True(t, ok, "the prior state is kept for an undeclared owner (tfsdk.UseStateForUnknown does nothing on a null prior state in this framework version, leaving the plan Unknown)")
}

// The description is what the docs are generated from. It said that an out-of-band owner change is "still
// surfaced on plan/refresh" for an omitted attribute; with the fix that holds only for a declared owner.
func TestUnitCertificateOwnerRoleName_DescriptionSaysDriftIsSurfacedOnlyWhenDeclared(t *testing.T) {
	schema, d := resourceCommandCertificateType{}.GetSchema(context.Background())
	require.False(t, d.HasError(), "%v", d)

	a := schema.Attributes["owner_role_name"]
	for name, text := range map[string]string{"description": a.Description, "markdown description": a.MarkdownDescription} {
		assert.NotContains(t, text, "still surfaced on plan/refresh", name)
		assert.Contains(t, text, "declared", name)
		assert.Contains(t, text, "reports the owner", name, "an omitted owner_role_name reports whatever owner the server holds")
	}
}

// The four ways the server comes to hold an owner that the config does not declare. Each one used to leave a
// permanent `owner_role_name: "Administrator" -> null` in every plan.
func TestUnitCertificateOwnerRoleName_UndeclaredOwnerHeldByServerPlansNoChange(t *testing.T) {
	// removed from config: the state still carries the owner a previous config declared.
	t.Run("removed from config", func(t *testing.T) {
		prior := certResourceState("PEM", "", "")
		prior.OwnerRoleName = types.String{Value: ownerTestServerOwner}

		p := planCertificate(t, &prior, types.String{Null: true}, nil)

		assert.Equal(t, types.String{Value: ownerTestServerOwner}, ownerOf(t, p.planned))
		p.requireNoChange(t)
	})

	// set out of band: nothing in state, then a refresh finds the owner on the certificate.
	t.Run("set out of band", func(t *testing.T) {
		state := refreshed(t, ownerTestServerOwner, certResourceState("PEM", "", ""))
		require.Equal(t, types.String{Value: ownerTestServerOwner}, state.OwnerRoleName, "the refresh reports the owner")

		p := planCertificate(t, &state, types.String{Null: true}, nil)

		assert.Equal(t, types.String{Value: ownerTestServerOwner}, ownerOf(t, p.planned))
		p.requireNoChange(t)
	})

	// server default owner at enrollment: a create plans the Computed owner_role_name as unknown, Create stores
	// null for it (TestUnitCertificateOwnerRoleName_CreateNeverPersistsUnknown), and the first refresh learns
	// the default owner Command assigned.
	t.Run("server default owner at enrollment", func(t *testing.T) {
		created := planCertificate(t, nil, types.String{Null: true}, nil)
		assert.Equal(t, types.String{Unknown: true}, ownerOf(t, created.planned), "a create plans an undeclared owner as known after apply")

		afterCreate := certResourceState("PEM", "", "") // what Create stores for it: null
		state := refreshed(t, ownerTestServerOwner, afterCreate)
		require.Equal(t, types.String{Value: ownerTestServerOwner}, state.OwnerRoleName, "the refresh after create reports the default owner")

		p := planCertificate(t, &state, types.String{Null: true}, nil)

		assert.Equal(t, types.String{Value: ownerTestServerOwner}, ownerOf(t, p.planned))
		p.requireNoChange(t)
	})

	// An unrelated change in the same plan makes the framework mark every Computed attribute with a null config
	// Unknown; the owner must come out of the modifier as the state's value, not Unknown and not null.
	t.Run("an unrelated change in the same plan keeps the owner", func(t *testing.T) {
		prior := certResourceState("PEM", "", "")
		prior.OwnerRoleName = types.String{Value: ownerTestServerOwner}

		p := planCertificate(t, &prior, types.String{Null: true}, func(c *CommandCertificate) {
			c.FriendlyName = types.String{Value: "renamed"}
		})

		assert.False(t, p.planned.Equal(p.prior), "the friendly_name change is a change")
		assert.Equal(t, types.String{Value: ownerTestServerOwner}, ownerOf(t, p.planned))
	})
}

// A declared owner_role_name is still compared with what the server holds, and a change is still applied.
func TestUnitCertificateOwnerRoleName_DeclaredOwnerStillDetectsDrift(t *testing.T) {
	const declared = "AuditorsRole"

	t.Run("an out-of-band change is a diff against the declared value", func(t *testing.T) {
		prior := certResourceState("PEM", "", "")
		prior.OwnerRoleName = types.String{Value: declared}
		// Someone changed the owner on the server; the refresh sees it.
		state := refreshed(t, ownerTestServerOwner, prior)
		require.Equal(t, types.String{Value: ownerTestServerOwner}, state.OwnerRoleName)

		p := planCertificate(t, &state, types.String{Value: declared}, nil)

		assert.Equal(t, types.String{Value: declared}, ownerOf(t, p.planned), "the plan restores the declared owner")
		assert.False(t, p.planned.Equal(p.prior), "and it is a change")
	})

	t.Run("a changed declared value is a diff", func(t *testing.T) {
		prior := certResourceState("PEM", "", "")
		prior.OwnerRoleName = types.String{Value: ownerTestServerOwner}

		p := planCertificate(t, &prior, types.String{Value: declared}, nil)

		assert.Equal(t, types.String{Value: declared}, ownerOf(t, p.planned))
		assert.False(t, p.planned.Equal(p.prior))
	})

	t.Run("the declared value matching the server is no change", func(t *testing.T) {
		prior := certResourceState("PEM", "", "")
		prior.OwnerRoleName = types.String{Value: declared}

		planCertificate(t, &prior, types.String{Value: declared}, nil).requireNoChange(t)
	})
}

// fakeOwnerCommand is a fake Command for Update that also answers PUT /Certificates/{id}/Owner, recording each
// body, and otherwise behaves like fakeCertLookupCommand.
type fakeOwnerCommand struct {
	*fakeCertLookupCommand

	mu         sync.Mutex
	ownerPuts  []string // request bodies
	ownerPutOK bool
}

func newFakeOwnerCommand(t *testing.T, owner string) *fakeOwnerCommand {
	t.Helper()
	f := &fakeOwnerCommand{fakeCertLookupCommand: newFakeCertLookupCommand(t), ownerPutOK: true}
	f.adjustGet = serverOwner(owner)
	return f
}

func (f *fakeOwnerCommand) server(t *testing.T) *httptest.Server {
	t.Helper()
	inner := f.fakeCertLookupCommand.server(t).Config.Handler
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/Owner") {
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.ownerPuts = append(f.ownerPuts, strings.TrimSpace(string(body)))
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// update runs Update from prior to plan against the fake.
func (f *fakeOwnerCommand) update(t *testing.T, prior, plan CommandCertificate) (*tfsdk.UpdateResourceResponse, CommandCertificate) {
	t.Helper()
	useDefaultPFXPasswordPolicy(t)
	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	req := tfsdk.UpdateResourceRequest{Plan: tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}, State: stateWith(t, schema, prior)}
	resp := &tfsdk.UpdateResourceResponse{State: stateWith(t, schema, prior)}
	res := resourceCommandCertificate{p: provider{configured: true, client: newTemplateTestClient(f.server(t))}}
	require.NotPanics(t, func() { res.Update(ctx, req, resp) })

	var out CommandCertificate
	if !resp.Diagnostics.HasError() {
		require.False(t, resp.State.Get(ctx, &out).HasError())
	}
	return resp, out
}

// plannedCertificate decodes a planned value into the resource's model, as Update receives it.
func plannedCertificate(t *testing.T, p certificatePlan) CommandCertificate {
	t.Helper()
	schema, d := resourceCommandCertificateType{}.GetSchema(context.Background())
	require.False(t, d.HasError(), "%v", d)
	var out CommandCertificate
	require.False(t, tfsdk.Plan{Schema: schema, Raw: p.planned}.Get(context.Background(), &out).HasError())
	return out
}

// The apply side of the original bug: with owner_role_name undeclared, Update sent nothing and stored the
// plan's null, so the next refresh wrote the owner back. Now the plan carries the owner, Update sends nothing
// and stores the owner, so the apply converges.
func TestUnitCertificateOwnerRoleName_UndeclaredOwnerApplyConverges(t *testing.T) {
	prior := certResourceState("PEM", "", "")
	prior.OwnerRoleName = types.String{Value: ownerTestServerOwner}

	// friendly_name changes, so there is an apply at all.
	p := planCertificate(t, &prior, types.String{Null: true}, func(c *CommandCertificate) {
		c.FriendlyName = types.String{Value: "renamed"}
	})
	f := newFakeOwnerCommand(t, ownerTestServerOwner)
	resp, out := f.update(t, prior, plannedCertificate(t, p))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, f.ownerPuts, "an undeclared owner is never sent")
	assert.Equal(t, types.String{Value: ownerTestServerOwner}, out.OwnerRoleName, "the state keeps the owner, so the refresh that follows finds nothing to change")
	assert.False(t, out.OwnerRoleName.Unknown)
}

// Changing a declared owner sends it, and stores it.
func TestUnitCertificateOwnerRoleName_DeclaredChangeIsApplied(t *testing.T) {
	prior := certResourceState("PEM", "", "")
	prior.OwnerRoleName = types.String{Value: ownerTestServerOwner}

	p := planCertificate(t, &prior, types.String{Value: "AuditorsRole"}, nil)
	f := newFakeOwnerCommand(t, ownerTestServerOwner)
	resp, out := f.update(t, prior, plannedCertificate(t, p))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, f.ownerPuts, 1, "the new owner is sent once")
	assert.JSONEq(t, `{"NewRoleName":"AuditorsRole"}`, f.ownerPuts[0])
	assert.Equal(t, types.String{Value: "AuditorsRole"}, out.OwnerRoleName)
}

// An explicit "" is still the declarative clear: it plans as "" (a known value, not null), Update sends the
// empty owner request, the state holds "", and a refresh of a certificate that now has no owner keeps "" so the
// config that declares it settles.
func TestUnitCertificateOwnerRoleName_ExplicitEmptyStringStillClears(t *testing.T) {
	prior := certResourceState("PEM", "", "")
	prior.OwnerRoleName = types.String{Value: ownerTestServerOwner}

	p := planCertificate(t, &prior, types.String{Value: ""}, nil)
	assert.Equal(t, types.String{Value: ""}, ownerOf(t, p.planned), "the sentinel is a known empty string")
	assert.False(t, p.planned.Equal(p.prior), "clearing an existing owner is a change")

	f := newFakeOwnerCommand(t, ownerTestServerOwner)
	resp, cleared := f.update(t, prior, plannedCertificate(t, p))
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, f.ownerPuts, 1)
	assert.JSONEq(t, `{}`, f.ownerPuts[0], "an empty owner request clears the owner")
	assert.Equal(t, types.String{Value: ""}, cleared.OwnerRoleName)

	// The certificate now has no owner; the refresh keeps the sentinel, and the plan is empty.
	state := refreshed(t, "", cleared)
	assert.Equal(t, types.String{Value: ""}, state.OwnerRoleName)
	planCertificate(t, &state, types.String{Value: ""}, nil).requireNoChange(t)
}

// Create and Update store the plan's owner_role_name. A create plans an undeclared owner as Unknown (the prior
// state is null, so useStateOrNullModifier has nothing to carry), and an Unknown value must never reach the
// state: "Provider returned invalid result object after apply ... unknown value". Create stores null, and the
// refresh that follows learns whichever owner Command assigned.
func TestUnitCertificateOwnerRoleName_CreateNeverPersistsUnknown(t *testing.T) {
	t.Run("PFX enrollment", func(t *testing.T) {
		r, plan := pfxEnrollmentWithTimeoutRecovery(t)
		plan.OwnerRoleName = types.String{Unknown: true}

		result, diags := r.enrollPFXV2(context.Background(), plan)

		require.False(t, diags.HasError(), "%v", diags)
		require.NotNil(t, result)
		assert.False(t, result.OwnerRoleName.Unknown, "an Unknown plan value must not be stored")
		assert.True(t, result.OwnerRoleName.Null, "no owner is known for the new certificate")
	})

	t.Run("CSR enrollment", func(t *testing.T) {
		useFakeOrphanClock(t)
		f := newTimedOutCSRFixture(t)
		row := csrOrphanRow(777, f.issued, time.Now().UTC())
		f.command.rows = []api.GetCertificateResponse{row}
		srv := httptest.NewTLSServer(f.command.handler())
		defer srv.Close()
		plan := newMinimalCSRPlan(f.csrPEM)
		plan.OwnerRoleName = types.String{Unknown: true}

		result, diags, _ := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", plan)

		require.False(t, diags.HasError(), "%v", diags)
		require.NotNil(t, result)
		assert.False(t, result.OwnerRoleName.Unknown, "an Unknown plan value must not be stored")
		assert.True(t, result.OwnerRoleName.Null, "no owner is known for the new certificate")
	})

	t.Run("declared owner is stored as planned", func(t *testing.T) {
		r, plan := pfxEnrollmentWithTimeoutRecovery(t)
		plan.OwnerRoleName = types.String{Value: ownerTestServerOwner}

		result, diags := r.enrollPFXV2(context.Background(), plan)

		require.False(t, diags.HasError(), "%v", diags)
		assert.Equal(t, types.String{Value: ownerTestServerOwner}, result.OwnerRoleName)
	})
}

func TestUnitCertificateOwnerRoleName_UpdateNeverPersistsUnknown(t *testing.T) {
	prior := certResourceState("PEM", "", "")
	prior.OwnerRoleName = types.String{Value: ownerTestServerOwner}
	plan := prior
	plan.OwnerRoleName = types.String{Unknown: true}

	f := newFakeOwnerCommand(t, ownerTestServerOwner)
	resp, out := f.update(t, prior, plan)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, f.ownerPuts, "an Unknown plan value is not a request to change the owner")
	assert.False(t, out.OwnerRoleName.Unknown, "an Unknown plan value must not be stored")
	assert.Equal(t, types.String{Value: ownerTestServerOwner}, out.OwnerRoleName, "it falls back to the owner already in state")
}

// Import: the owner the server holds is part of the imported state, whichever way the certificate itself was
// obtained, and a config that omits owner_role_name then plans no change for it. ImportState used to read the
// owner only when it had to encode the PEM from the certificate record, so an import that downloaded or
// recovered the certificate reported no owner and only the refresh that follows an import filled it in.
func TestUnitCertificateOwnerRoleName_ImportPopulatesOwnerAndPlansNoChange(t *testing.T) {
	for _, tc := range []struct {
		name          string
		hasPrivateKey bool
	}{
		{"key recovered (PFX-enrolled)", true},
		{"certificate downloaded (CSR-enrolled)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restorePFXPasswordFormatGlobals(t)

			const cn = "tf-owner-import.example.com"
			root, intermediate, leaf, leafKey := buildSANLeaf(t, cn)
			pfxDER, err := pkcs12.Encode(rand.Reader, leafKey, leaf, []*x509.Certificate{intermediate, root}, "otp-password")
			require.NoError(t, err)
			certGetResp := api.GetCertificateResponse{
				Id:            203,
				HasPrivateKey: tc.hasPrivateKey,
				ContentBytes:  base64.StdEncoding.EncodeToString(leaf.Raw),
				KeyAlgorithm:  "RSA",
				KeySizeInBits: 2048,
				OwnerRoleName: ownerTestServerOwner,
				SerialNumber:  leaf.SerialNumber.String(),
			}
			// A download answers with the leaf and its chain.
			srv := newImportSANsMockServer(t, certGetResp, pfxDER, leaf, intermediate, root)
			defer srv.Close()
			r := resourceCommandCertificate{p: provider{configured: true, client: newImportSANsMockClient(t, srv)}}

			ctx := context.Background()
			schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
			require.False(t, d.HasError(), "%v", d)
			resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}
			r.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: "203"}, resp)
			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

			var imported CommandCertificate
			require.False(t, resp.State.Get(ctx, &imported).HasError())
			assert.Equal(t, types.String{Value: ownerTestServerOwner}, imported.OwnerRoleName, "import reports the owner the certificate has")

			p := planCertificate(t, &imported, types.String{Null: true}, nil)
			assert.Equal(t, types.String{Value: ownerTestServerOwner}, ownerOf(t, p.planned), "a config without owner_role_name keeps it")
			assert.True(t, ownerOf(t, p.planned).Equal(ownerOf(t, p.prior)))
		})
	}
}

// pfxEnrollmentWithTimeoutRecovery returns a resource wired to a fake Command whose PFX enrollment request
// times out and which then shows exactly one matching certificate, so enrollPFXV2 adopts it and builds its
// result from the plan it was given, together with a minimal plan for it.
func pfxEnrollmentWithTimeoutRecovery(t *testing.T) (resourceCommandCertificate, *CommandCertificate) {
	t.Helper()
	const (
		commonName = "tf-unit-owner-role.example.com"
		password   = "TestPassword123!"
	)
	leaf, leafKey := buildSelfSignedLeaf(t, commonName)
	pfxDER, err := pkcs12.Encode(rand.Reader, leafKey, leaf, nil, password)
	require.NoError(t, err)

	orphan := realisticOrphanCert(777, commonName, "SomeTemplate", time.Now().UTC())
	orphan.Thumbprint = "AABBCCDDEEFF00112233445566778899AABBCCDD"
	orphan.SerialNumber = "01"
	orphan.IssuerDN = "CN=Test Root CA"
	orphan.CertRequestId = 999

	srv := httptest.NewTLSServer(certSearchAndRecoverHandler(t, []api.GetCertificateResponse{orphan}, base64.StdEncoding.EncodeToString(pfxDER)))
	t.Cleanup(srv.Close)
	client, sdkClient := newTimeoutMockClient(t, srv, "Enrollment/PFX", nil)
	return resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}, newMinimalPFXPlan(commonName, password)
}
