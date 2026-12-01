package blocks

import (
	"archive/zip"
	"bytes"
)

// zipExtract 从 zip 字节里取出一个成员（板块在线包 zhb.zip 解 tdxzs3.cfg / tdxzs.cfg）。
func zipExtract(zb []byte, name string) ([]byte, bool) {
	r, err := zip.NewReader(bytes.NewReader(zb), int64(len(zb)))
	if err != nil {
		return nil, false
	}
	for _, f := range r.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				return nil, false
			}
			defer rc.Close()
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(rc); err != nil {
				return nil, false
			}
			return buf.Bytes(), true
		}
	}
	return nil, false
}
