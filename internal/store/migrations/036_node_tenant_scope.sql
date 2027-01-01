-- 036: 节点快照和自动标签的唯一键包含属主。
-- 参考 SQL。实际幂等执行见 migrateNodePoolOwnership 和 migrateTenantNodeTags。
-- 重建标签表的事务同时隔离多账户旧库中的检测结果和标签，旧版的属主回填无法证明数据归属。

CREATE UNIQUE INDEX idx_nodes_user_node_key ON nodes(user_id, node_key);
DROP INDEX IF EXISTS idx_nodes_node_key;

CREATE TABLE node_tags_tenant (
    user_id INTEGER NOT NULL DEFAULT 0,
    node_key TEXT NOT NULL,
    tag TEXT NOT NULL,
    PRIMARY KEY (user_id, node_key, tag)
);
INSERT OR IGNORE INTO node_tags_tenant (user_id, node_key, tag)
SELECT user_id, node_key, tag FROM node_tags;
DROP TABLE node_tags;
ALTER TABLE node_tags_tenant RENAME TO node_tags;
CREATE INDEX IF NOT EXISTS idx_node_tags_tag ON node_tags(tag);
CREATE INDEX IF NOT EXISTS idx_node_tags_user_id ON node_tags(user_id);
