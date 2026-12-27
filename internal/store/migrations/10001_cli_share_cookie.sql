CREATE TABLE cli_share_cookies (
    account_id INTEGER PRIMARY KEY REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    ciphertext BLOB NOT NULL
);
