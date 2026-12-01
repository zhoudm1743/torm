package db

import (
	"strings"
	"sync"
)

// 表名命名策略（GORM 风格，全局配置，用户决定单复数）：
// 此前复数化逻辑在 db/migration 各有一份实现，model 层则完全不复数化，
// 且 model 的 SingularTable 配置是从未生效的死代码 —— 现统一收口到本文件。
//
// 规则：
//   - 显式的 TableName()/GetTableName() 返回值永不转换（用户明确指定）
//   - 仅「类型名推断」走策略：snake_case → (可选)复数化 → 前缀/后缀

var (
	namingMu       sync.RWMutex
	namingSingular = false // 默认复数（与 GORM 一致：User -> users）
	namingPrefix   string
	namingSuffix   string
)

// SetSingularTable 设置表名推断是否使用单数（true: User->user；false: User->users，默认）
func SetSingularTable(singular bool) {
	namingMu.Lock()
	defer namingMu.Unlock()
	namingSingular = singular
}

// IsSingularTable 当前是否为单数表名模式
func IsSingularTable() bool {
	namingMu.RLock()
	defer namingMu.RUnlock()
	return namingSingular
}

// SetTablePrefix 设置推断表名的统一前缀
func SetTablePrefix(prefix string) {
	namingMu.Lock()
	defer namingMu.Unlock()
	namingPrefix = prefix
}

// SetTableSuffix 设置推断表名的统一后缀
func SetTableSuffix(suffix string) {
	namingMu.Lock()
	defer namingMu.Unlock()
	namingSuffix = suffix
}

// TablePrefix 当前表前缀
func TablePrefix() string {
	namingMu.RLock()
	defer namingMu.RUnlock()
	return namingPrefix
}

// TableSuffix 当前表后缀
func TableSuffix() string {
	namingMu.RLock()
	defer namingMu.RUnlock()
	return namingSuffix
}

// InferTableName 从 Go 类型名推断表名（命名策略的唯一执行点）：
// snake_case -> 按配置复数化 -> 前缀/后缀
func InferTableName(typeName string) string {
	name := toSnakeCase(typeName)
	if !IsSingularTable() {
		name = Pluralize(name)
	}
	if p := TablePrefix(); p != "" && !strings.HasPrefix(name, p) {
		name = p + name
	}
	if s := TableSuffix(); s != "" && !strings.HasSuffix(name, s) {
		name = name + s
	}
	return name
}

// Pluralize 将单数名词转换为复数形式（简化版英文复数规则，全库唯一实现）
func Pluralize(word string) string {
	if word == "" {
		return word
	}

	lowerWord := strings.ToLower(word)

	// 特殊情况处理
	switch lowerWord {
	case "person":
		return strings.Replace(word, "person", "people", 1)
	case "child":
		return strings.Replace(word, "child", "children", 1)
	case "man":
		return strings.Replace(word, "man", "men", 1)
	case "woman":
		return strings.Replace(word, "woman", "women", 1)
	case "mouse":
		return strings.Replace(word, "mouse", "mice", 1)
	case "goose":
		return strings.Replace(word, "goose", "geese", 1)
	case "foot":
		return strings.Replace(word, "foot", "feet", 1)
	case "tooth":
		return strings.Replace(word, "tooth", "teeth", 1)
	}

	// 以 s, x, z, ch, sh 结尾的加 es
	if strings.HasSuffix(lowerWord, "s") ||
		strings.HasSuffix(lowerWord, "x") ||
		strings.HasSuffix(lowerWord, "z") ||
		strings.HasSuffix(lowerWord, "ch") ||
		strings.HasSuffix(lowerWord, "sh") {
		return word + "es"
	}

	// 以辅音字母+y结尾的，变y为ies
	if strings.HasSuffix(lowerWord, "y") && len(word) > 1 {
		beforeY := lowerWord[len(lowerWord)-2]
		if !strings.ContainsRune("aeiou", rune(beforeY)) {
			return word[:len(word)-1] + "ies"
		}
	}

	// 以 f 或 fe 结尾的，变 f 为 ves
	if strings.HasSuffix(lowerWord, "f") {
		return word[:len(word)-1] + "ves"
	}
	if strings.HasSuffix(lowerWord, "fe") {
		return word[:len(word)-2] + "ves"
	}

	// 一般情况加 s
	return word + "s"
}
