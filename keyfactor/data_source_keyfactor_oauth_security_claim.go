package keyfactor

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

type dataSourceOAuthSecurityClaimType struct{}

func (r dataSourceOAuthSecurityClaimType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	return tfsdk.Schema{
		Attributes: map[string]tfsdk.Attribute{
			"id": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "Internal ID of the claim.",
			},
			"description": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string containing the description of the OAuth security claim in Keyfactor",
			},
			"claim_type": {
				Type:                types.StringType,
				Required:            true,
				Description:         "A string containing the claim type of the OAuth security claim in Keyfactor",
				MarkdownDescription: "A string containing the claim type of the OAuth security claim in Keyfactor. For allowed possible values, please refer to the `Claim Type String` values in ClaimType table in the [Command REST API documentation](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityClaimsPOST.htm).",
			},
			"claim_value": {
				Type:        types.StringType,
				Required:    true,
				Description: "A string containing the claim value of the OAuth security claim in Keyfactor",
			},
			"provider_authentication_scheme": {
				Type:        types.StringType,
				Required:    true,
				Description: "Authentication scheme of the identity provider associated with the OAuth security claim, used together with `claim_type` and `claim_value` to look up the claim.",
			},
			"provider": {
				Type: types.ObjectType{
					AttrTypes: OAuthSecurityClaimAuthenticationProviderType,
				},
				Computed:    true,
				Description: "The identity provider associated with the OAuth security claim, as Command reports it. Fields: `id` (Keyfactor Command ID of the identity provider, a GUID), `authentication_scheme` (authentication scheme of the identity provider, for example `System`) and `display_name` (display name of the identity provider).",
			},
		},
		Description: "Reads an existing security claims from Keyfactor Command using the V1 `/Security/Claims` API. Compatible with Keyfactor Command versions 11+.",
	}, nil
}

func (r dataSourceOAuthSecurityClaimType) NewDataSource(ctx context.Context, p tfsdk.Provider) (tfsdk.DataSource, diag.Diagnostics) {
	return dataSourceOauthSecurityClaim{
		p: *(p.(*provider)),
	}, nil
}

type dataSourceOauthSecurityClaim struct {
	p provider
}

func (r dataSourceOauthSecurityClaim) Read(ctx context.Context, request tfsdk.ReadDataSourceRequest, response *tfsdk.ReadDataSourceResponse) {
	tflog.Info(ctx, "Read called on OAuth security claim data source")

	data, ok := getDataSource[OAuthSecurityClaim](ctx, &request.Config, &response.Diagnostics)
	if !ok {
		return
	}

	claimType := data.ClaimType.Value
	claimValue := data.ClaimValue.Value
	authenticationScheme := data.ProviderAuthenticationScheme.Value
	tflog.SetField(ctx, "claim_type", claimType)

	remoteState, caseInsensitive, err := getSecurityClaimByTypeAndValueAndScheme(ctx, r.p.sdkClient, claimType, claimValue, authenticationScheme)
	if err != nil {
		summary, detail := securityClaimDataSourceReadError(err, claimType, claimValue, authenticationScheme)
		response.Diagnostics.AddError(summary, detail)
		return
	}

	tflog.Debug(ctx, "Data source was able to pull OAuth security claim from remote source")

	if caseInsensitive {
		summary, detail := caseInsensitiveMatchWarning("claim_value", "claim", claimValue, remoteState.GetClaimValue())
		response.Diagnostics.AddAttributeWarning(path.Root("claim_value"), summary, detail)
	}

	var result = mapOAuthSecurityClaimQueryResult(remoteState, *data)

	tflog.Debug(ctx, "Saving OAuth security claim to state")

	ok = updateState(ctx, &response.State, &response.Diagnostics, result)
	if !ok {
		return
	}

	tflog.Debug(ctx, "OAuth security claim data source read successfully.")
}
