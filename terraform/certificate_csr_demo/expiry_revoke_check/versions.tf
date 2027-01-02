terraform {
  required_providers {
    keyfactor = {
      source = "keyfactor-pub/keyfactor"
    }
    tls = {
      source  = "hashicorp/tls"
      version = ">= 4.0"
    }
  }
}

provider "keyfactor" {}
provider "tls" {}
