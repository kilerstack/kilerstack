package project

import "testing"

func TestCheckStorageEnv(t *testing.T) {
	ok := []map[string]string{{"STORAGE_QUOTA_MB": "0"}, {"STORAGE_QUOTA_MB": "500"}, {"STORAGE_QUOTA_MB": ""}}
	for _, kv := range ok {
		if err := checkStorageEnv(kv); err != nil {
			t.Errorf("%v: %v", kv, err)
		}
	}
	bad := []map[string]string{{"STORAGE_QUOTA_MB": "-1"}, {"STORAGE_QUOTA_MB": "1GB"}, {"OTHER": "1"}}
	for _, kv := range bad {
		if err := checkStorageEnv(kv); err == nil {
			t.Errorf("%v: want an error", kv)
		}
	}
}
