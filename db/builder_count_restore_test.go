package db

import "testing"

// TestCountRestoresQueryConfig 回归：Count() 会临时改写 selectColumns/selectRaws/limit/offset，
// 调用结束后（包括连接失败等提前返回路径）必须完整恢复，
// 否则同一 builder 链式调用中 Count 之后的 Get 会永久丢失 SelectRaw 列与分页配置。
func TestCountRestoresQueryConfig(t *testing.T) {
	qb := NewQueryBuilder("conn_not_configured_for_count_restore_test").
		From("posts").
		Select("posts.id", "posts.title").
		SelectRaw("(SELECT COUNT(*) FROM comments WHERE comments.post_id = posts.id) AS comment_count").
		Limit(20).
		Offset(40)

	// 连接未配置，Count 必然失败；此处只关心配置是否被恢复
	_, _ = qb.Count()

	if len(qb.selectColumns) != 2 || qb.selectColumns[0] != "posts.id" || qb.selectColumns[1] != "posts.title" {
		t.Errorf("selectColumns 未恢复: %v", qb.selectColumns)
	}
	if len(qb.selectRaws) != 1 {
		t.Fatalf("selectRaws 未恢复，期望 1 条，实际 %d 条", len(qb.selectRaws))
	}
	if qb.selectRaws[0].Raw == "" {
		t.Error("selectRaws[0].Raw 为空")
	}
	if qb.limitCount != 20 {
		t.Errorf("limit 未恢复，期望 20，实际 %d", qb.limitCount)
	}
	if qb.offsetCount != 40 {
		t.Errorf("offset 未恢复，期望 40，实际 %d", qb.offsetCount)
	}
}
