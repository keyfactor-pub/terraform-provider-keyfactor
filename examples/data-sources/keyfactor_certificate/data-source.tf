provider "keyfactor" {
  username = "COMMAND\\your_username"
  password = "your_api_password"
  hostname = "mykfinstance.kfdelivery.com"
}

data "keyfactor_certificate" "cert_w_pass_cn" {
  identifier   = "k8s-ingress"                                # Using certificate common name (CN)
  key_password = "choose a password for private key recovery" # Optional. This is bad practice. Use TF_VAR_<variable_name> instead.
}

data "keyfactor_certificate" "cert_w_pass_tp" {
  identifier   = "FF41F242C323712E8C17DECF4E6AEBFB3646F966"   # Using certificate thumbprint
  key_password = "choose a password for private key recovery" # Optional. This is bad practice. Use TF_VAR_<variable_name> instead.
}

data "keyfactor_certificate" "cert_w_pass_id" {
  identifier   = "1"                                          # Using Keyfactor Command certificate ID
  key_password = "choose a password for private key recovery" # Optional. This is bad practice. Use TF_VAR_<variable_name> instead.
}

data "keyfactor_certificate" "cert_wo_pass_cn" {
  # key_password is optional: when it is not set, the provider generates a password for private key recovery,
  # so the private key is still returned if Command holds it (the template's KeyRetention is not None).
  identifier = "my-ca-cert" # Using certificate common name (CN)
}

data "keyfactor_certificate" "cert_wo_pass_tp" {
  # key_password is optional: when it is not set, the provider generates a password for private key recovery,
  # so the private key is still returned if Command holds it (the template's KeyRetention is not None).
  identifier = "FF41F242C323712E8C17DECF4E6AEBFB3646F966" # Using certificate thumbprint
}

data "keyfactor_certificate" "cert_wo_pass_id" {
  # key_password is optional: when it is not set, the provider generates a password for private key recovery,
  # so the private key is still returned if Command holds it (the template's KeyRetention is not None).
  identifier = "1" # Using Keyfactor Command certificate ID
}
