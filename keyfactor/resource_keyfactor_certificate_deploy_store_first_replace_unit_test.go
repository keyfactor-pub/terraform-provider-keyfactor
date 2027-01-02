package keyfactor

import (
	"context"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// "The store shows it" and "already present" mean THE certificate being deployed (its certificate id), never just
// some certificate at the alias. When a different certificate holds the alias and the deployment is meant to replace
// it (overwrite), success is not reported until the deployed certificate itself is there, and a job that succeeded
// while the store keeps listing the old certificate is "no effect", not a confirmation.
//
// The deployed certificate is 7. A different certificate (99, or 5 for the in-place certificate_id change) holds
// "alias". The store-first rule must neither confirm on the old certificate nor mistake it for a state that was
// already there. These tests pin that property; it held before the store-first change as well, so they also pass
// against c835661.

// listOtherCertificateAt makes the store list a DIFFERENT certificate at alias: Command's listing of certificate 7
// has no location in this store (its Locations are empty) and the inventory entry holds only the other certificate.
func (f *jobFake) listOtherCertificateAt(alias string, otherID int) {
	f.locations = nil
	f.inventory = []api.CertStoreInventory{{Name: alias, Certificates: []api.InventoriedCertificate{{Id: otherID}}}}
}

// ---- Create: the alias is held by a different certificate ----

func TestUnitStoreFirst_Replace_Create_AnotherCertificateAtTheAliasIsNotConfirmation(t *testing.T) {
	t.Run("the old certificate stays: not confirmed, pending", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 99)
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }

		resp := createWith(t, context.Background(), f.server(t), planWith("250ms"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, 1, f.postCount("Add"), "the deployment replaces the old entry, so the job is submitted")
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
		assert.False(t, deploymentInventoryConfirmed(stateModel(t, resp.State)))
		assert.Contains(t, allWarnings(t, resp), "not yet confirmed")
		assert.GreaterOrEqual(t, f.polls, 2, "the job was followed: the old certificate at the alias is not a reason to stop")
	})

	t.Run("confirmed once the inventory shows our certificate at the alias, though the job still looks queued", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 99)
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 3 {
				f.listCertificate() // our certificate replaces the old one
			}
		}
		ctx := withDeadline(t, 3*time.Second)

		resp := createWith(t, ctx, f.server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NoError(t, ctx.Err(), "the wait must end on its own, not run into the bound")
		assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State))
		assert.GreaterOrEqual(t, f.polls, 3, "not confirmed before our certificate was at the alias")
	})

	t.Run("our certificate under another alias is not confirmation either", func(t *testing.T) {
		f := &jobFake{}
		f.locations = []api.CertificateLocations{locationOf("store-1", "elsewhere", 0)}
		f.inventory = []api.CertStoreInventory{
			{Name: "alias", Certificates: []api.InventoriedCertificate{{Id: 99}}},
			{Name: "elsewhere", Certificates: []api.InventoriedCertificate{{Id: 7}}},
		}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }

		resp := createWith(t, context.Background(), f.server(t), planWith("250ms"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, 1, f.postCount("Add"), "being in the store under another alias is not being deployed at this alias")
		assert.Equal(t, deploymentStatusPending, trackingOf(t, resp.State).Status)
	})

	t.Run("a job that succeeded while the store keeps listing the old certificate is no effect, not a confirmation", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 99)
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 1 {
				f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
				f.history = append(f.history, inventoryRow(101)) // an inventory after the job: still the old certificate
			}
		}
		ctx := withDeadline(t, 20*time.Second)

		resp := createWith(t, ctx, f.server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NoError(t, ctx.Err(), "the wait must end by itself (consecutive fresh inventories), not run into the bound")
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
		assert.False(t, deploymentInventoryConfirmed(stateModel(t, resp.State)))
		assert.Contains(t, allWarnings(t, resp), "succeeded but the certificate is not in the store inventory")
	})

	t.Run("a job that succeeded and no inventory since is still not a confirmation", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 99)
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.completeOnPoll(1, "job-add", 100, false)

		resp := createWith(t, context.Background(), f.server(t), planWith("250ms"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
		assert.Contains(t, allWarnings(t, resp), "not yet confirmed")
	})
}

// ---- Create: no alias (the entry name is not ours to name) ----

// With no alias, "ours" is the certificate id of the leaf of an entry (or Command's location of the certificate in the
// store at chain level 0): another certificate in the store, or this certificate in another store, is neither.
func TestUnitStoreFirst_Replace_Create_EmptyAliasNeedsOurCertificateIdInThisStore(t *testing.T) {
	emptyAlias := func() CommandCertificateDeployment {
		p := planWith("250ms")
		p.CertificateAlias = types.String{Value: ""}
		return p
	}

	t.Run("another certificate in the store and ours only in another store: not confirmed", func(t *testing.T) {
		f := &jobFake{}
		f.locations = []api.CertificateLocations{locationOf("another-store", "alias", 0)}
		f.inventory = []api.CertStoreInventory{{Name: "entry", Certificates: []api.InventoriedCertificate{{Id: 99}}}}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }

		resp := createWith(t, context.Background(), f.server(t), emptyAlias())

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, 1, f.postCount("Add"), "the other certificate in the store does not count as ours being deployed")
		assert.Equal(t, deploymentStatusPending, trackingOf(t, resp.State).Status)
		assert.Contains(t, allWarnings(t, resp), "not yet confirmed")
	})

	t.Run("confirmed once our certificate id is the leaf of an entry", func(t *testing.T) {
		f := &jobFake{}
		f.inventory = []api.CertStoreInventory{{Name: "entry", Certificates: []api.InventoriedCertificate{{Id: 99}}}}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 3 {
				f.inventory = []api.CertStoreInventory{{Name: "entry", Certificates: []api.InventoriedCertificate{{Id: 7}}}}
			}
		}
		plan := emptyAlias()
		plan.DeploymentTimeout = types.String{Value: "1h"}
		ctx := withDeadline(t, 3*time.Second)

		resp := createWith(t, ctx, f.server(t), plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NoError(t, ctx.Err())
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State))
		assert.GreaterOrEqual(t, f.polls, 3, "not confirmed before our certificate was in the store")
	})
}

// ---- Update: certificate_id changed in place (overwrite), the old certificate remains at the alias ----

func inPlaceCertificateChange(timeout string) (prior, plan CommandCertificateDeployment) {
	prior = tracked(deploymentStatusConfirmed, "job-old", 50)
	prior.CertificateId = types.Int64{Value: 5} // the certificate now at the alias
	prior.Overwrite = types.Bool{Value: true}
	prior.DeploymentTimeout = types.String{Value: timeout}
	plan = prior
	plan.CertificateId = types.Int64{Value: 7} // the certificate to deploy over it
	return prior, plan
}

func TestUnitStoreFirst_Replace_Update_OldCertificateAtTheAliasIsNotConfirmation(t *testing.T) {
	t.Run("the old certificate stays: not confirmed, pending", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 5)
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		prior, plan := inPlaceCertificateChange("250ms")

		resp := updateWith(t, context.Background(), f.server(t), prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, 1, f.postCount("Add"))
		m := stateModel(t, resp.State)
		assert.EqualValues(t, 7, m.CertificateId.Value)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingFromModel(m))
		assert.False(t, deploymentInventoryConfirmed(m), "the old certificate at the alias must not confirm the new one")
		assert.Contains(t, allWarnings(t, resp), "not yet confirmed")
	})

	t.Run("confirmed once the inventory shows the new certificate at the alias", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 5)
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 3 {
				f.listCertificate()
			}
		}
		prior, plan := inPlaceCertificateChange("1h")
		ctx := withDeadline(t, 3*time.Second)

		resp := updateWith(t, ctx, f.server(t), prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NoError(t, ctx.Err())
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State))
		assert.GreaterOrEqual(t, f.polls, 3, "not confirmed before the new certificate was at the alias")
	})

	t.Run("a job that succeeded while the old certificate remains is no effect", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 5)
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 1 {
				f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
				f.history = append(f.history, inventoryRow(101))
			}
		}
		prior, plan := inPlaceCertificateChange("1h")
		ctx := withDeadline(t, 20*time.Second)

		resp := updateWith(t, ctx, f.server(t), prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NoError(t, ctx.Err(), "the wait must end by itself, not run into the bound")
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
		assert.Contains(t, allWarnings(t, resp), "succeeded but the certificate is not in the store inventory")
	})
}

// ---- Delete: another certificate at the alias is not "our certificate listed before" ----

// The store lists a different certificate at the alias when the removal is submitted, so the deployed certificate was
// not listed there: its absence proves nothing about the removal job (and is not a removal of the other certificate's
// entry confirmed as ours). The job decides.
func TestUnitStoreFirst_Replace_Delete_AnotherCertificateAtTheAliasIsNotOurCertificateListedBefore(t *testing.T) {
	st := func(timeout string) CommandCertificateDeployment {
		s := deleteState()
		s.DeploymentTimeout = types.String{Value: timeout}
		return s
	}

	t.Run("job queued: not confirmed, state kept", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 99)
		f.history = []api.JobHistoryEntry{inventoryRow(50)}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }

		resp := deleteWith(t, context.Background(), f.server(t), st("250ms"))

		require.True(t, resp.Diagnostics.HasError())
		assert.Contains(t, allErrors(t, resp), "job-remove")
		assert.False(t, resp.State.Raw.IsNull())
	})

	t.Run("the job succeeds: confirmed by the job and the store", func(t *testing.T) {
		f := &jobFake{}
		f.listOtherCertificateAt("alias", 99)
		f.history = []api.JobHistoryEntry{inventoryRow(50)}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 3 {
				f.finish("job-remove", managementRow(200, "job-remove", api.JobStatusCompleted, api.JobResultSuccess, ""))
			}
		}

		resp := deleteWith(t, withDeadline(t, 10*time.Second), f.server(t), st("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, resp.State.Raw.IsNull())
		assert.GreaterOrEqual(t, f.polls, 3, "not confirmed before the job succeeded")
	})
}
