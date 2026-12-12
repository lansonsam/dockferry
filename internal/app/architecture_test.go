package app

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 只解析 import，连当前平台不参与编译的实现一起检查。跨模块测试放在 app。
func TestAPIModuleBoundaries(t *testing.T) {
	const api = "dockferry.local/core/internal/api/"
	root := filepath.Join("..", "api")
	files := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		dir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			// 外部测试包可以导入被测模块自身。
			if strings.HasPrefix(imp, api) && imp != api+filepath.ToSlash(dir) {
				t.Errorf("%s 直接依赖 %s，请在模块中声明窄接口并由 app 注入", files.Position(spec.Pos()), imp)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
