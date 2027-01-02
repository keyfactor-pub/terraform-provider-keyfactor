# Resources are organised into topic files:
#   versions.tf     : terraform + required_providers
#   providers.tf    : provider configurations
#   variables.tf    : input variables
#   keys.tf         : tls_private_key, tls_cert_request, and Ed448 external data source (only with enable_ed448)
#   certificates.tf : keyfactor_certificate resources (CSR enrollment)
#   outputs.tf      : output values
#
# Ed448 is OFF by default (var.enable_ed448 = false): the kfclab CA rejects it. Enable it
# only against a CA that issues Ed448: make lifecycle TF_VAR_enable_ed448=true
