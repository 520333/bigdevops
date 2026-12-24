package models

import (
	"database/sql/driver"
	"fmt"
	"strings"
)

type StringArray []string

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
