-- 035: nodes 快照表新增 insecure 列,持久化订阅节点显式声明的 skip-cert-verify / insecure=1 标记。
-- 与 internal/store/store.go migrate() 中的 addNodeInsecureColumn 调用保持同步。
-- 旧数据兼容:既有行默认 0;首次迁移时自动从已有 clash_opts 的 skip-cert-verify 回填一次。
ALTER TABLE nodes ADD COLUMN insecure INTEGER NOT NULL DEFAULT 0;
