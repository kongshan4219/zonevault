# 字体来源

`SourceCodePro-Regular.otf`、`SourceCodePro-Semibold.otf` 来自 Adobe Source Code Pro，
SIL Open Font License 1.1，允许随项目重新分发。原型和 React 前端使用相同字体文件，
用于品牌、数字及等宽数据；中文文案使用系统 CJK 字体栈，不随包分发。

- 原型字体：`designs/zonevault/assets/fonts/`。
- React 字体：`web-ui/src/assets/fonts/`，由 Vite 打包到嵌入资源，不请求外部字体服务。
- [完整字体许可](../../web-ui/public/assets/SourceCodePro-LICENSE.txt)随构建复制到
  `internal/webui/dist/assets/SourceCodePro-LICENSE.txt`；原型目录也附带同一许可。

替换字体时保持两处文件一致，并同步许可。

[返回原型说明](README.md)
