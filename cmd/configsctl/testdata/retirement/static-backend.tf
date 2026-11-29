locals {
  settings = jsondecode(file("${path.root}/../../modules/contracts/state-backend.json"))
  backend_path = local.settings.path
  unrelated = var.unavailable
}

terraform {
  backend "local" {
    path = local.backend_path
  }
  encryption {
    key_provider "pbkdf2" "state" {
      passphrase = "${var.vault_tofu_state_passphrase}"
      iterations = 200000
      hash_function = "sha256"
    }
    method "aes_gcm" "state" {
      keys = key_provider.pbkdf2.state
    }
    state {
      method = method.aes_gcm.state
      enforced = true
    }
  }
}

variable "vault_tofu_state_passphrase" {
  type = string
  sensitive = true
}
