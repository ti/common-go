package postgres

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

// ConvertSQL convert sql to pgsql
func ConvertSQL(query string) string {
	query = strings.ReplaceAll(query, "`", `"`)
	query = replaceQuestionMarks(query)
	return query
}

// ScanArrayToJSON convert postgres array to JSON
func ScanArrayToJSON(src string) (string, error) {
	var data []string
	err := pq.Array(&data).Scan([]byte(src))
	if err != nil {
		return "", err
	}
	result, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	return string(result), nil
}

// TextArray converts a JSON list that has strings in it to a postgres array. Both put a
// string in quotes, but in an array a backslash only says that the next character
// stands for itself: \n of JSON would be an n, and \u0026, which is &, a u0026.
func TextArray(list []byte) ([]byte, error) {
	var data []any
	decoder := json.NewDecoder(bytes.NewReader(list))
	decoder.UseNumber()
	if err := decoder.Decode(&data); err != nil {
		return nil, err
	}
	array, err := Array(data)
	return []byte(array), err
}

// Array is a postgres array of texts and numbers, for a parameter. The server gives
// it the type of the column that it is compared with.
func Array(members []any) (string, error) {
	array, err := pq.Array(members).Value()
	if err != nil {
		return "", err
	}
	return fmt.Sprint(array), nil
}

func replaceQuestionMarks(sql string) string {
	re := regexp.MustCompile(`\?`)
	count := 0
	// Replace ? with $n, where n is an incrementing number
	sql = re.ReplaceAllStringFunc(sql, func(match string) string {
		count++
		return "$" + strconv.Itoa(count)
	})
	return sql
}
