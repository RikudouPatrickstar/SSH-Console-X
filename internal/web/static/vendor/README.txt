本目录包含从 npm 下载并随项目分发的第三方前端资源，用于离线环境运行：

1. xterm.js 5.5.0
   - 文件：xterm.js、xterm.css
   - 来源：https://www.npmjs.com/package/@xterm/xterm
   - 许可证：MIT

2. @xterm/addon-fit 0.10.0
   - 文件：addon-fit.js
   - 来源：https://www.npmjs.com/package/@xterm/addon-fit
   - 许可证：MIT

3. @xterm/addon-canvas 0.7.0
   - 文件：addon-canvas.js
   - 来源：https://www.npmjs.com/package/@xterm/addon-canvas
   - 许可证：MIT
   - 本地修正：忽略移动设备模拟环境中 devicePixelContentBoxSize 返回 CSS 像素而非常规设备像素时对 canvas 分辨率尺寸的覆盖。
