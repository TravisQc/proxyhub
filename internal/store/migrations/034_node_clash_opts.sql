-- 034: nodes 快照表新增 clash_opts 列,保存 Clash YAML 完整代理参数(JSON)。
-- 与 internal/store/store.go migrate() 中的 addColumnIfMissing 调用保持同步。
-- 旧数据兼容:既有行默认 ''(无原始 Clash 扩展参数),下轮刷新按新解析填充。
ALTER TABLE nodes ADD COLUMN clash_opts TEXT NOT NULL DEFAULT '';
