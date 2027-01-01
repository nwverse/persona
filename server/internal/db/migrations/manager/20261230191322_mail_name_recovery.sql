-- Explicit, account-bound recovery of only the old Mail display name. The old account ID,
-- complete public JSON, secrets, client ciphertext and sync/archive settings are never copied here.
CREATE TABLE mail_name_recovery (
    storage_key        text NOT NULL CHECK (storage_key <> ''),
    extension_key      text NOT NULL CHECK (extension_key <> ''),
    installation_scope text NOT NULL CHECK (installation_scope <> ''),
    installed_at       timestamptz NOT NULL,
    provider           text NOT NULL CHECK (provider <> ''),
    version            text NOT NULL CHECK (version <> ''),
    email_normalized   text NOT NULL CHECK (email_normalized <> ''),
    mail_provider      text NOT NULL CHECK (mail_provider <> ''),
    display_name       text NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (installation_scope, email_normalized, mail_provider)
);

CREATE INDEX mail_name_recovery_storage_idx
    ON mail_name_recovery (storage_key, provider, installed_at);

CREATE INDEX mail_name_recovery_generation_idx
    ON mail_name_recovery (extension_key, installed_at);
