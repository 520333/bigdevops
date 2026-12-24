package models

import (
	"database/sql/driver"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

type StringArray []string

// whereIP 在 IP 列表字段里精确找一个 IP。列表用 | 拼接，早期数据可能是 JSON 数组。
// 不能直接用 %ip%，否则 10.0.0.1 会匹配到 10.0.0.10
func whereIP(ip string, columns ...string) *gorm.DB {
	q := Db.Where("1 = 0")
	for _, col := range columns {
		q = q.Or(col+" = ?", ip)
		for _, pattern := range []string{ip + "|%", "%|" + ip, "%|" + ip + "|%", `%"` + ip + `"%`} {
			q = q.Or(col+" LIKE ?", pattern)
		}
	}
	return q
}

func (m StringArray) Value() (driver.Value, error) {
	str := strings.Join(m, "|")
	return str, nil
}

func (a *StringArray) Scan(value interface{}) error {
	var s string
	switch v := value.(type) {
	case nil:
		*a = nil
		return nil
	case []byte:
		s = string(v)
	case string:
		s = v
	default:
		return fmt.Errorf("StringArray 不支持的数据类型 %T", value)
	}
	*a = strings.Split(s, "|")
	return nil
}
