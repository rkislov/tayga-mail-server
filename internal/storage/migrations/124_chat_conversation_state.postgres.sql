-- +goose Up
CREATE TABLE IF NOT EXISTS chat_post_reactions (
 post_id TEXT NOT NULL REFERENCES chat_posts(id) ON DELETE CASCADE,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 emoji_name TEXT NOT NULL,
 created_at BIGINT NOT NULL,
 PRIMARY KEY (post_id,user_id,emoji_name)
);
CREATE TABLE IF NOT EXISTS chat_thread_members (
 post_id TEXT NOT NULL REFERENCES chat_posts(id) ON DELETE CASCADE,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 following INTEGER NOT NULL DEFAULT 1 CHECK (following IN (0,1)),
 last_viewed_at BIGINT NOT NULL DEFAULT 0,
 PRIMARY KEY (post_id,user_id)
);
CREATE INDEX IF NOT EXISTS chat_thread_members_user ON chat_thread_members(user_id,following,post_id);

-- Existing participants were implicitly following the conversation in channel history.
INSERT INTO chat_thread_members(post_id,user_id,last_viewed_at)
SELECT participant.post_id,participant.user_id,member.last_viewed_at
FROM (
    SELECT p.id AS post_id,p.user_id,p.channel_id
    FROM chat_posts p
    WHERE p.root_id='' AND EXISTS (SELECT 1 FROM chat_posts r WHERE r.root_id=p.id AND r.root_id<>'')
    UNION
    SELECT root_id,user_id,channel_id FROM chat_posts WHERE root_id<>''
) participant
JOIN chat_members member ON member.channel_id=participant.channel_id AND member.user_id=participant.user_id
WHERE 1=1
ON CONFLICT(post_id,user_id) DO NOTHING;

-- +goose Down
DROP TABLE chat_thread_members;
DROP TABLE chat_post_reactions;
