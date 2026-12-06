# -------------------------------------------------------------------------
# Private keys and CSRs : generated locally by the hashicorp/tls provider.
#
# WARNING: Private keys are stored in Terraform state. Use a remote backend
# with encryption at rest (e.g. S3 + KMS) for production workloads.
# -------------------------------------------------------------------------

# -------------------------------------------------------------------------
# Minimal : RSA 2048 (CSR with CN only)
# -------------------------------------------------------------------------
resource "tls_private_key" "minimal_csr" {
  algorithm = "RSA"
  rsa_bits  = 2048
}

resource "tls_cert_request" "minimal_csr" {
  private_key_pem = tls_private_key.minimal_csr.private_key_pem
  subject {
    common_name = "tf-demo-minimal-csr${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# Full : EC P-521 with SANs
# -------------------------------------------------------------------------
resource "tls_private_key" "full_csr" {
  algorithm   = "ECDSA"
  ecdsa_curve = "P521"
}

resource "tls_cert_request" "full_csr" {
  private_key_pem = tls_private_key.full_csr.private_key_pem
  subject {
    common_name = "tf-demo-full-csr${local.dns_suffix}.example.com"
  }
  dns_names    = ["tf-demo-full-csr${local.dns_suffix}.example.com", "alt.tf-demo-full-csr${local.dns_suffix}.example.com"]
  ip_addresses = ["10.0.0.1"]
}

# -------------------------------------------------------------------------
# RSA 2048-bit key
# -------------------------------------------------------------------------
resource "tls_private_key" "rsa_2048" {
  algorithm = "RSA"
  rsa_bits  = 2048
}

resource "tls_cert_request" "rsa_2048" {
  private_key_pem = tls_private_key.rsa_2048.private_key_pem
  subject {
    common_name = "tf-demo-csr-rsa2048${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# RSA 3072-bit key
# -------------------------------------------------------------------------
resource "tls_private_key" "rsa_3072" {
  algorithm = "RSA"
  rsa_bits  = 3072
}

resource "tls_cert_request" "rsa_3072" {
  private_key_pem = tls_private_key.rsa_3072.private_key_pem
  subject {
    common_name = "tf-demo-csr-rsa3072${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# RSA 4096-bit key
# -------------------------------------------------------------------------
resource "tls_private_key" "rsa_4096" {
  algorithm = "RSA"
  rsa_bits  = 4096
}

resource "tls_cert_request" "rsa_4096" {
  private_key_pem = tls_private_key.rsa_4096.private_key_pem
  subject {
    common_name = "tf-demo-csr-rsa4096${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# RSA 8192-bit key
# -------------------------------------------------------------------------
resource "tls_private_key" "rsa_8192" {
  algorithm = "RSA"
  rsa_bits  = 8192
}

resource "tls_cert_request" "rsa_8192" {
  private_key_pem = tls_private_key.rsa_8192.private_key_pem
  subject {
    common_name = "tf-demo-csr-rsa8192${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# ECC P-256 key
# -------------------------------------------------------------------------
resource "tls_private_key" "ecc_p256" {
  algorithm   = "ECDSA"
  ecdsa_curve = "P256"
}

resource "tls_cert_request" "ecc_p256" {
  private_key_pem = tls_private_key.ecc_p256.private_key_pem
  subject {
    common_name = "tf-demo-csr-ecc256${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# ECC P-384 key
# -------------------------------------------------------------------------
resource "tls_private_key" "ecc_p384" {
  algorithm   = "ECDSA"
  ecdsa_curve = "P384"
}

resource "tls_cert_request" "ecc_p384" {
  private_key_pem = tls_private_key.ecc_p384.private_key_pem
  subject {
    common_name = "tf-demo-csr-ecc384${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# ECC P-521 key
# -------------------------------------------------------------------------
resource "tls_private_key" "ecc_p521" {
  algorithm   = "ECDSA"
  ecdsa_curve = "P521"
}

resource "tls_cert_request" "ecc_p521" {
  private_key_pem = tls_private_key.ecc_p521.private_key_pem
  subject {
    common_name = "tf-demo-csr-ecc521${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# Ed25519 key
#
# Requires the CA to support Ed25519 signatures.
# -------------------------------------------------------------------------
resource "tls_private_key" "ed25519" {
  algorithm = "ED25519"
}

resource "tls_cert_request" "ed25519" {
  private_key_pem = tls_private_key.ed25519.private_key_pem
  subject {
    common_name = "tf-demo-csr-ed25519${local.dns_suffix}.example.com"
  }
}

# -------------------------------------------------------------------------
# Ed448 key + CSR : generated via OpenSSL through the external data source
#
# The hashicorp/tls provider does not support Ed448. gen_ed448_csr.sh uses
# openssl (>= 1.1.1) to generate a stable private key (.ed448_key.pem) and
# a deterministic CSR (Ed448 signatures are deterministic per RFC 8032, so
# the same key + subject always produces identical CSR bytes : no drift).
#
# Prerequisites: an OpenSSL (not LibreSSL) >= 1.1.1 and python3. The script
# prints a clear error, with OpenSSL's own stderr, when the openssl in use
# cannot do Ed448.
#
# Only generated when var.enable_ed448 is true (default false), so no
# OpenSSL is needed otherwise; see keyfactor_certificate.ed448.
# -------------------------------------------------------------------------
data "external" "ed448_csr" {
  count   = var.enable_ed448 ? 1 : 0
  program = ["bash", "${path.module}/gen_ed448_csr.sh"]
  query = {
    suffix = local.dns_suffix
  }
}
