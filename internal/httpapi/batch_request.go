package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
)

// maxBatchBodyBytes 与打包下载的容量尺度一致，容纳单页 200 项及跨页多选。
const maxBatchBodyBytes = 1 << 20

// decodeBatchRequest 在服务层执行前读取完整的有界请求体，拒绝超限及尾随 JSON。
func decodeBatchRequest(w http.ResponseWriter, r *http.Request, dst any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBatchBodyBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, dst)
}
