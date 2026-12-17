terraform {
  required_providers {
    keyfactor = {
      source  = "keyfactor-pub/keyfactor"
      version = "~> 2.9"
    }
  }
}

provider "keyfactor" {}

# ---------------------------------------------------------------------------
# keyfactor_certificate_authority write-only secret probe (NOT a harness demo).
#
# Question: does an update PUT that carries none of explicit_password, auth_certificate,
# auth_certificate_password, client_secret clear the credential Command stores? The schema descriptions
# say it does ("removing it from config clears the stored credential on the next apply"); that came from
# reading the PUT semantics, not from a lab. This probe measures it on a throwaway CA record (never a lab
# CA): create it with a known secret, record what GET shows for the four fields (only their SHAPE, see
# `make api-ca-secret-shape` in the provider root), apply once more with the secret left out of the
# configuration, and record the shape again.
#
#   variant = oauth     client_secret (and the OAuth settings it needs; Command rejects client_secret
#                       without client_id/token_url)
#   variant = cert      auth_certificate + auth_certificate_password (throwaway authcert.pfx)
#   variant = explicit  explicit_user + explicit_password
#   variant = live      oauth against a gateway Command can reach, force_save = false, so Command's own
#                       connection test uses whatever credential it holds
#
# Two ways to reach "the next apply has no secret in config":
#   B  the CA is managed: created with the secret, then the secret is removed from the configuration
#   A  the CA is imported (state rm + import): an imported CA holds null for the secrets
# ---------------------------------------------------------------------------
locals {
  oauth    = contains(["oauth", "live"], var.variant)
  cert     = var.variant == "cert"
  explicit = var.variant == "explicit"
}

resource "keyfactor_certificate_authority" "probe" {
  logical_name = "TFSecretProbe-${var.variant}${var.suffix}"
  host_name    = var.host_name
  ca_type      = 1
  force_save   = var.force_save

  standalone                          = false
  new_end_entity_on_renew_and_reissue = true
  configuration_tenant                = "fakeTenant"
  forest_root                         = "fakeTenant"
  monitor_thresholds                  = var.monitor_thresholds

  token_url     = local.oauth ? var.token_url : null
  client_id     = local.oauth ? var.client_id : null
  scope         = local.oauth && var.scope != "" ? var.scope : null
  audience      = local.oauth && var.audience != "" ? var.audience : null
  client_secret = local.oauth && var.declare_secret ? var.known_secret : null

  auth_certificate          = local.cert && var.declare_secret ? filebase64("${path.module}/authcert.pfx") : null
  auth_certificate_password = local.cert && var.declare_secret ? var.auth_certificate_password : null

  explicit_credentials = local.explicit ? true : null
  explicit_user        = local.explicit ? "probe-domain\\probe-user" : null
  explicit_password    = local.explicit && var.declare_secret ? var.known_secret : null
}

output "ca_id" {
  description = "ID of the probe certificate authority."
  value       = keyfactor_certificate_authority.probe.id
}
