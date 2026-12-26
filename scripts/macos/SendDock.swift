import AppKit
import WebKit
import Foundation

// Local control credentials must never follow a redirect.
private final class LocalOnly: NSObject, URLSessionTaskDelegate {
    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest,
                    completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}

@main
@MainActor
final class Desktop: NSObject, NSApplicationDelegate, NSWindowDelegate, WKUIDelegate, WKNavigationDelegate {
    static func main() {
        let app = NSApplication.shared
        let delegate = Desktop()
        app.setActivationPolicy(.regular)
        app.delegate = delegate
        withExtendedLifetime(delegate) { app.run() }
    }
    private var window: NSWindow!
    private var web: WKWebView!
    private let demo = Bundle.main.object(forInfoDictionaryKey: "SendDockDemo") as? Bool == true
    private var label: String { demo ? "SendDock 本机体验" : "SendDock" }
    private var mode: String { demo ? "demo" : "desk" }
    private var binary: URL { Bundle.main.executableURL!.deletingLastPathComponent().appendingPathComponent("senddock") }
    private var child: Process?
    private var launchURL: URL?
    private var input = Data()
    private var waiting = [String]()
    private var ending = false
    private var owned = false
    private var statusItem: NSStatusItem?
    private var progress: NSProgressIndicator!
    private var output = Pipe()
    // The receiving helper must not outlive a crashed or force-quit app.
    private let lifetime = Pipe()
    private var lockPending = false


    func applicationDidFinishLaunching(_ notification: Notification) {
        buildMenu()
        let wc = WKWebViewConfiguration()
        wc.websiteDataStore = .nonPersistent()
        wc.preferences.javaScriptCanOpenWindowsAutomatically = false
        web = WKWebView(frame: .zero, configuration: wc)
        web.navigationDelegate = self
        web.uiDelegate = self
        web.allowsBackForwardNavigationGestures = false
        let frame = NSScreen.main?.visibleFrame ?? NSRect(x:0,y:0,width:1280,height:850)
        let width = min(1180, frame.width * 0.91)
        let height = min(795, frame.height * 0.9)
        window = NSWindow(contentRect:NSRect(x:0,y:0,width:width,height:height),
            styleMask:[.titled,.closable,.miniaturizable,.resizable],
            backing:.buffered,defer:false)
        window.delegate=self
        window.title = label
        window.isReleasedWhenClosed = false
        window.minSize = NSSize(width:710,height:515)
        window.contentView = web
        window.center()
        window.setFrameAutosaveName(label + "-main")
        progress = NSProgressIndicator()
        progress.style = .spinning
        progress.translatesAutoresizingMaskIntoConstraints = false
        web.addSubview(progress)
        NSLayoutConstraint.activate([
            progress.centerXAnchor.constraint(equalTo:web.centerXAnchor),
            progress.centerYAnchor.constraint(equalTo:web.centerYAnchor)
        ])
        progress.startAnimation(nil)
        if !demo { NSApp.servicesProvider = self }
        showWindow()
        launch()
    }

    private func buildMenu() {
        let menu = NSMenu()
        let main = NSMenu()
        main.addItem(withTitle:"关于 " + label,action:#selector(NSApplication.orderFrontStandardAboutPanel(_:)),keyEquivalent:"")
        main.addItem(.separator())
        main.addItem(withTitle:"隐藏 " + label,action:#selector(NSApplication.hide(_:)),keyEquivalent:"h")
        main.addItem(withTitle:"退出 " + label,action:#selector(NSApplication.terminate(_:)),keyEquivalent:"q")
        menu.addItem(withTitle:label,action:nil,keyEquivalent:"").submenu = main
        let file = NSMenu(title:"文件")
        file.addItem(withTitle:"选择文件或文件夹…",action:#selector(pick),keyEquivalent:"o").target = self
        file.addItem(withTitle:"关闭窗口并继续后台收发",action:#selector(NSWindow.performClose(_:)),keyEquivalent:"w")
        menu.addItem(withTitle:"文件",action:nil,keyEquivalent:"").submenu=file
        let edit = NSMenu(title:"编辑")
        for (name,selector,key) in [("撤销","undo:","z"),("剪切","cut:","x"),("复制","copy:","c"),("粘贴","paste:","v"),("全选","selectAll:","a")] {
            edit.addItem(withTitle:name,action:Selector(selector),keyEquivalent:key)
        }
        menu.addItem(withTitle:"编辑",action:nil,keyEquivalent:"").submenu=edit
        let windows = NSMenu(title:"窗口")
        windows.addItem(withTitle:"显示传输中心",action:#selector(showWindow),keyEquivalent:"1").target=self
        windows.addItem(withTitle:"最小化",action:#selector(NSWindow.performMiniaturize(_:)),keyEquivalent:"m")
        menu.addItem(withTitle:"窗口",action:nil,keyEquivalent:"").submenu=windows
        NSApp.mainMenu=menu
        NSApp.windowsMenu=windows
        let status = NSStatusBar.system.statusItem(withLength:NSStatusItem.squareLength)
        status.button?.image=NSImage(systemSymbolName:"paperplane",accessibilityDescription:label)
        status.button?.toolTip=label
        let sm=NSMenu()
        sm.addItem(withTitle:"显示 " + label,action:#selector(showWindow),keyEquivalent:"").target=self
        sm.addItem(withTitle:"选择文件或文件夹…",action:#selector(pick),keyEquivalent:"").target=self
        if !demo { sm.addItem(withTitle:"锁定传输中心",action:#selector(lock),keyEquivalent:"").target=self }
        sm.addItem(.separator())
        sm.addItem(withTitle:"退出并锁定 SendDock",action:#selector(NSApplication.terminate(_:)),keyEquivalent:"")
        status.menu=sm
        statusItem=status
    }
    // Explicit menu locks reach the worker even when the web view is hidden
    // or suspended. Closing or minimizing the window is not a process exit.
    @objc private func lock() {
        guard !demo, !lockPending, launchURL != nil else {return}
        lockPending=true
        localControl(quit:false) { [weak self] ok in
            guard let self=self, !self.ending else {return}
            self.lockPending=false
            if ok {
                self.web.evaluateJavaScript("window.dispatchEvent(new Event('senddock-lock'));void 0")
            } else {
                self.warning("未能确认锁定","请退出 SendDock 后重新启动。")
            }
        }
    }
    private func localControl(quit:Bool, done:@escaping (Bool)->Void) {
        let action=quit ? "quit" : "lock"
        guard let url=launchURL, let key=url.fragment, let port=url.port,
              let endpoint=URL(string:"http://127.0.0.1:\(port)/api/\(action)") else {done(false);return}
        var request=URLRequest(url:endpoint,timeoutInterval:5)
        request.httpMethod="POST"
        request.setValue(key,forHTTPHeaderField:"X-SendDock")
        let cfg=URLSessionConfiguration.ephemeral
        cfg.httpShouldSetCookies=false
        let session=URLSession(configuration:cfg,delegate:LocalOnly(),delegateQueue:nil)
        session.dataTask(with:request) { _, response, error in
            let ok = error == nil && (response as? HTTPURLResponse)?.statusCode == 200
            DispatchQueue.main.async {done(ok)}
        }.resume()
        session.finishTasksAndInvalidate()
    }
    @objc private func showWindow() {
        guard let w=window else {return}
        NSApp.activate(ignoringOtherApps:true)
        if w.isMiniaturized {w.deminiaturize(nil)}
        w.makeKeyAndOrderFront(nil)
    }
    @objc private func pick() {
        showWindow()
        let p=NSOpenPanel()
        p.canChooseDirectories=true
        p.canChooseFiles=true
        p.allowsMultipleSelection=true
        p.prompt="添加到发送列表"
        p.beginSheetModal(for:window) { [weak self] response in
            if response == .OK {self?.forward(p.urls.map { $0.path })}
        }
    }
    func applicationShouldHandleReopen(_ sender:NSApplication,hasVisibleWindows flag:Bool)->Bool {
        showWindow()
        return true
    }
    func application(_ sender:NSApplication,openFiles filenames:[String]) {
        forward(filenames)
        sender.reply(toOpenOrPrint:.success)
    }
    @objc func sendFiles(_ pasteboard:NSPasteboard,userData:String?,error:AutoreleasingUnsafeMutablePointer<NSString>) {
        guard let urls=pasteboard.readObjects(forClasses:[NSURL.self],options:[.urlReadingFileURLsOnly:true]) as? [URL], !urls.isEmpty else {
            error.pointee="请选择本地文件或文件夹。"
            return
        }
        forward(urls.map { $0.path })
    }
    private func forward(_ files:[String]) {
        showWindow()
        waiting.append(contentsOf:files)
        guard launchURL != nil, !waiting.isEmpty else {return}
        let helper=Process()
        helper.executableURL=binary
        helper.arguments=[mode,"--no-open","--"]+waiting
        helper.standardOutput=FileHandle.nullDevice
        helper.standardError=FileHandle.nullDevice
        helper.terminationHandler={ [weak self] p in
            if p.terminationStatus != 0 {
                DispatchQueue.main.async { self?.warning("添加文件失败","请检查所选文件的访问权限，或从传输中心重新选择。") }
            }
        }
        do { try helper.run(); waiting.removeAll() }
        catch { warning("无法添加文件",error.localizedDescription) }
    }
    private func launch() {
        let worker=Process()
        worker.executableURL=binary
        worker.arguments=[mode,"--no-open","--parent-pipe"]
        worker.standardInput=lifetime
        worker.standardOutput=output
        worker.standardError=output
        output.fileHandleForReading.readabilityHandler={ [weak self] h in
            let block=h.availableData
            if block.isEmpty {h.readabilityHandler=nil; return}
            DispatchQueue.main.async {self?.consume(block)}
        }
        worker.terminationHandler={ [weak self] p in
            let status=p.terminationStatus
            DispatchQueue.main.asyncAfter(deadline:.now()+0.35) {self?.didExit(status)}
        }
        child=worker
        do {try worker.run()}
        catch {warning("无法启动本机服务",error.localizedDescription); NSApp.terminate(nil)}
    }
    private func consume(_ block:Data) {
        guard launchURL==nil, !ending else {return}
        if input.count<16384 {input.append(block)}
        let text=String(decoding:input,as:UTF8.self)
        for line in text.components(separatedBy:"\n").dropLast() {
            guard let url=URL(string:line),url.scheme=="http",url.host=="127.0.0.1",
                  url.port != nil,url.path=="/",(url.fragment?.count ?? 0)>=20 else {continue}
            launchURL=url
            owned=text.contains("SendDock 已启动")
            input.removeAll()
            web.load(URLRequest(url:url))
            forward([])
            return
        }
    }
    private func didExit(_ status:Int32) {
        guard !ending else {return}
        if status != 0 || launchURL == nil {
            let first=String(decoding:input,as:UTF8.self).components(separatedBy:"\n").first ?? ""
            let msg=first.hasPrefix("SendDock:") ? String(first.prefix(240)) : "请重新启动 \(label)，或检查本地配置目录权限。"
            warning("本机收发进程已停止",msg)
            NSApp.terminate(nil)
        } else if owned { NSApp.terminate(nil) }
    }
    private func warning(_ title:String,_ message:String) {
        let alert=NSAlert()
        alert.messageText=title
        alert.informativeText=message
        alert.runModal()
    }
    func applicationShouldTerminate(_ sender:NSApplication) -> NSApplication.TerminateReply {
        // If the app attached to an existing desk started from the CLI,
        // the helper is not our child. An explicit Quit still ends its session.
        guard !owned, launchURL != nil, !ending else {return .terminateNow}
        ending=true
        localControl(quit:true) { _ in NSApp.reply(toApplicationShouldTerminate:true) }
        return .terminateLater
    }
    func applicationWillTerminate(_ notification:Notification) {
        ending=true
        try? lifetime.fileHandleForWriting.close()
        output.fileHandleForReading.readabilityHandler=nil
        if let p=child, p.isRunning { p.terminate() }
    }
    func webView(_ webView:WKWebView,decidePolicyFor action:WKNavigationAction,
                 decisionHandler:@escaping (WKNavigationActionPolicy)->Void) {
        guard let url=action.request.url,let origin=launchURL,url.scheme==origin.scheme,
            url.host==origin.host,url.port==origin.port, url.user==nil,url.password==nil,
            url.path=="/",action.targetFrame?.isMainFrame == true else {decisionHandler(.cancel);return}
        decisionHandler(.allow)
    }
    func webView(_ webView:WKWebView,didFinish navigation:WKNavigation!) { progress.stopAnimation(nil); progress.removeFromSuperview() }
    func webViewWebContentProcessDidTerminate(_ webView:WKWebView) {
        if let url=launchURL {webView.load(URLRequest(url:url))}
    }
    func webView(_ webView:WKWebView,runOpenPanelWith parameters:WKOpenPanelParameters,
                 initiatedByFrame frame:WKFrameInfo,completionHandler:@escaping ([URL]?)->Void) {
        let panel=NSOpenPanel()
        panel.allowsMultipleSelection=parameters.allowsMultipleSelection
        panel.canChooseDirectories=false
        panel.canChooseFiles=true
        panel.beginSheetModal(for:window) {r in completionHandler(r == .OK ? panel.urls:nil)}
    }
}
