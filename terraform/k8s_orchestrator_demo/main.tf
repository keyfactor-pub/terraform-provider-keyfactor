terraform {
  required_providers {
    keyfactor = {
      source  = "keyfactor-pub/keyfactor"
      version = "~> 2.9"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "~> 2.0"
    }
  }
}

provider "keyfactor" {}

locals {
  # k8s_credentials_file and k8s_context have NO defaults: they are the kubeconfig and context of the
  # lab Command is running against, declared by the lab env file (KFCLAB_KUBECONFIG, KFCLAB_KUBE_CONTEXT)
  # and exported by the Makefile after harness/lab-preflight.sh has checked that the cluster and Command
  # are the same lab. A hard-coded default here once created Kubernetes secrets on the WRONG cluster.
  k8s_config_path = pathexpand(var.k8s_credentials_file)
}

provider "kubernetes" {
  config_path    = local.k8s_config_path
  config_context = var.k8s_context
}
