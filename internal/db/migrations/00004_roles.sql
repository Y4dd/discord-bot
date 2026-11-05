-- +goose Up
CREATE TABLE role_panels (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id    INTEGER NOT NULL,
    channel_id  INTEGER NOT NULL,
    message_id  INTEGER NOT NULL DEFAULT 0,
    title       TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    style       TEXT    NOT NULL DEFAULT 'buttons', -- buttons | dropdown
    exclusive   INTEGER NOT NULL DEFAULT 0          -- 1 = members may hold only one role from the panel
);
CREATE INDEX role_panels_guild ON role_panels (guild_id);

CREATE TABLE role_panel_options (
    panel_id INTEGER NOT NULL REFERENCES role_panels (id) ON DELETE CASCADE,
    role_id  INTEGER NOT NULL,
    label    TEXT    NOT NULL,
    emoji    TEXT    NOT NULL DEFAULT '',
    position INTEGER NOT NULL,
    PRIMARY KEY (panel_id, role_id)
);

-- +goose Down
DROP TABLE role_panel_options;
DROP TABLE role_panels;
