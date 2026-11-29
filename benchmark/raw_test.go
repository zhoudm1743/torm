package benchmark

import (
	"fmt"
	"testing"
	"time"
)

// 原生 database/sql 基线：所有 ORM 数字的锚点

var (
	rawInsertSQL = fmt.Sprintf("INSERT INTO users (username, email, age, status, created_at, updated_at) VALUES (%s,%s,%s,%s,%s,%s)",
		placeholder(1), placeholder(2), placeholder(3), placeholder(4), placeholder(5), placeholder(6))
	rawNow = "2006-01-02 15:04:05"
)

func BenchmarkRaw_ReadByPK(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)
	stmt, err := db.Prepare(fmt.Sprintf("SELECT id, username, email, age, status, created_at, updated_at FROM users WHERE id = %s", placeholder(1)))
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var u User
		var created, updated string
		err := stmt.QueryRow(benchUserID).Scan(
			&u.ID, &u.Username, &u.Email, &u.Age, &u.Status, &created, &updated)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRaw_ReadByEmail(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)
	stmt, err := db.Prepare(fmt.Sprintf("SELECT id, username, email, age, status, created_at, updated_at FROM users WHERE email = %s", placeholder(1)))
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var u User
		var created, updated string
		err := stmt.QueryRow(benchUserEmail).Scan(
			&u.ID, &u.Username, &u.Email, &u.Age, &u.Status, &created, &updated)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRaw_ListPage(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)
	stmt, err := db.Prepare(fmt.Sprintf("SELECT id, username, email, age, status, created_at, updated_at FROM users WHERE status = %s ORDER BY id DESC LIMIT 20 OFFSET 40", placeholder(1)))
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := stmt.Query("active")
		if err != nil {
			b.Fatal(err)
		}
		for rows.Next() {
			var u User
			var created, updated string
			if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.Age, &u.Status, &created, &updated); err != nil {
				b.Fatal(err)
			}
		}
		rows.Close()
	}
}

func BenchmarkRaw_Count(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)
	stmt, err := db.Prepare(fmt.Sprintf("SELECT COUNT(*) FROM users WHERE status = %s", placeholder(1)))
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var n int64
		if err := stmt.QueryRow("active").Scan(&n); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRaw_Join(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)
	stmt, err := db.Prepare(`SELECT p.id, p.title, u.username FROM posts p
		JOIN users u ON u.id = p.author_id ORDER BY p.id DESC LIMIT 20`)
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := stmt.Query()
		if err != nil {
			b.Fatal(err)
		}
		for rows.Next() {
			var p PostWithAuthor
			if err := rows.Scan(&p.ID, &p.Title, &p.Username); err != nil {
				b.Fatal(err)
			}
		}
		rows.Close()
	}
}

func BenchmarkRaw_Insert(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tx, err := db.Begin()
		if err != nil {
			b.Fatal(err)
		}
		now := time.Now().Format(rawNow)
		_, err = tx.Exec(rawInsertSQL,
			"raw_insert_user", "raw_insert@example.com", 30, "active", now, now)
		if err != nil {
			b.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRaw_Update(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)
	stmt, err := db.Prepare(fmt.Sprintf("UPDATE users SET age = 31, updated_at = %s WHERE id = %s", placeholder(1), placeholder(2)))
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := stmt.Exec(time.Now().Format("2006-01-02 15:04:05.000000"), benchUserID); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRaw_BatchInsert100(b *testing.B) {
	ensureDataset(b)
	db := openRaw(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tx, err := db.Begin()
		if err != nil {
			b.Fatal(err)
		}
		stmt, err := tx.Prepare(rawInsertSQL)
		if err != nil {
			b.Fatal(err)
		}
		now := time.Now().Format(rawNow)
		for j := 0; j < 100; j++ {
			if _, err := stmt.Exec(fmt.Sprintf("raw_batch_%d", j), fmt.Sprintf("raw_batch_%d@example.com", j), 30, "active", now, now); err != nil {
				b.Fatal(err)
			}
		}
		stmt.Close()
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
}
