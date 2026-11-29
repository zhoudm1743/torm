package model

import (
	"fmt"

	"github.com/zhoudm1743/torm/db"
	"github.com/zhoudm1743/torm/migration"
)

// AutoMigrate 将一个或多个模型迁移到数据库（使用 default 连接）
//
// 这是迁移模型的推荐入口，避免了内嵌 BaseModel 的方法提升问题：
//
//	torm.AutoMigrate(&User{}, &Post{})
//
// 等价的底层用法是 (&User{}).AutoMigrate(&User{})，但必须显式传入模型实例。
func AutoMigrate(models ...interface{}) error {
	return AutoMigrateOn("default", models...)
}

// AutoMigrateOn 使用指定连接迁移一个或多个模型
func AutoMigrateOn(connectionName string, models ...interface{}) error {
	if len(models) == 0 {
		return fmt.Errorf("AutoMigrate 需要至少一个模型实例")
	}

	manager := db.DefaultManager()
	conn, err := manager.Connection(connectionName)
	if err != nil {
		return fmt.Errorf("获取数据库连接失败: %w", err)
	}

	migrator := migration.NewAutoMigrator(conn)
	migrator.SetCacheEnabled(true)

	for _, m := range models {
		tableName := GetModelMeta(m).TableName
		if tableName == "" {
			return fmt.Errorf("无法确定模型 %T 的表名", m)
		}
		if err := migrator.MigrateModel(m, tableName); err != nil {
			return fmt.Errorf("迁移模型 %s 失败: %w", tableName, err)
		}
	}

	return nil
}
