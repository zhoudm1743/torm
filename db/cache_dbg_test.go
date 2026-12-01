package db

import (
	"testing"
	"time"
)

func TestTagEvictionDebug(t *testing.T) {
	c := NewMemoryCache()
	key := "k1"
	if err := c.SetWithTags(key, "v1", time.Minute, []string{"products"}); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Get(key); err != nil || v != "v1" {
		t.Fatalf("写入后读取失败: %v %v", v, err)
	}
	if err := c.DeleteByTags([]string{"products"}); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Get(key); err == nil {
		t.Fatalf("标签删除后仍能读到: %v", v)
	}
}
