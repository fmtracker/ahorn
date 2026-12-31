-- Settings of the bot itself that outlive a restart and that every process follows, such as the
-- presence /bot-profile sets: value is JSON, updated_at Unix seconds.
CREATE TABLE bot_settings (
    key text PRIMARY KEY,
    value text NOT NULL,
    updated_at bigint NOT NULL
);
