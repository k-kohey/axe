// Compiled into every thunk that shows a #Preview. The main thunk holds the macro as the
// user wrote it, and the compiler expands it to a type with an unpredictable name:
//
//     struct $s...: DeveloperToolsSupport.PreviewRegistry {
//         static func makePreview() throws -> DeveloperToolsSupport.Preview {
//             DeveloperToolsSupport.Preview("Title") { ... }
//         }
//     }
//
// Apple's Preview has no API to read the view back. A declaration of this module wins over
// an imported module of the same name, though, so the expansion binds to the namespace below
// and hands its body to axe. Everything the expansion refers to must be declared there; a
// missing name is a compile error, never a wrong preview.
//
// This file must not import the user's module: its types could shadow the names used here.
import DeveloperToolsSupport
import MachO
import SwiftUI
import UIKit

@available(iOS 17.0, *)
typealias _AxePreviewTrait = PreviewTrait<Preview.ViewTraits>
@available(iOS 17.0, *)
typealias _AxeImageResource = ImageResource
@available(iOS 17.0, *)
typealias _AxeColorResource = ColorResource

// The thunk keeps the deployment target of the app, which may be older than #Preview.
enum DeveloperToolsSupport {
    // Types of Apple's module that code may refer to by their full name.
    @available(iOS 17.0, *)
    typealias ImageResource = _AxeImageResource
    @available(iOS 17.0, *)
    typealias ColorResource = _AxeColorResource

    @available(iOS 17.0, *)
    protocol PreviewRegistry {
        static var fileID: String { get }
        static var line: Int { get }
        static var column: Int { get }
        @MainActor static func makePreview() throws -> Preview
    }

    /// Thrown by the expansion when the #Preview is marked @available for a newer OS.
    struct PreviewUnavailable: Error, CustomStringConvertible {
        var description: String { "this #Preview is not available on the simulator's iOS version" }
    }

    // Traits are accepted but have no effect: SwiftUI has no public API to apply them.
    @available(iOS 17.0, *)
    @MainActor
    struct Preview {
        let traits: [_AxePreviewTrait]
        let makeViewController: @MainActor () -> UIViewController

        /// Ignoring a layout trait only changes the framing. A PreviewModifier may supply the
        /// data the preview needs, so the user has to know that it was not applied.
        var warning: String? {
            String(describing: traits).contains("PreviewModifierTrait(")
                ? "the .modifier(...) trait of this #Preview is not supported and was ignored" : nil
        }

        init(
            _ name: String? = nil, traits: _AxePreviewTrait...,
            body: @escaping @MainActor () -> any SwiftUI.View
        ) {
            self.traits = traits
            makeViewController = { UIHostingController(rootView: AnyView(body())) }
        }

        init(
            _ name: String? = nil, traits: _AxePreviewTrait...,
            body: @escaping @MainActor () -> UIView
        ) {
            self.traits = traits
            makeViewController = { _axeContainer(filledWith: body()) }
        }

        init(
            _ name: String? = nil, traits: _AxePreviewTrait...,
            body: @escaping @MainActor () -> UIViewController
        ) {
            self.traits = traits
            makeViewController = body
        }
    }
}

@MainActor
private func _axeContainer(filledWith view: UIView) -> UIViewController {
    let container = UIViewController()
    container.view.backgroundColor = .systemBackground
    view.frame = container.view.bounds
    view.translatesAutoresizingMaskIntoConstraints = true
    view.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    container.view.addSubview(view)
    return container
}

@MainActor
private func _axeErrorScreen(_ message: String) -> UIViewController {
    let label = UILabel()
    label.text = "axe: \(message)"
    label.numberOfLines = 0
    label.textAlignment = .center
    label.textColor = .systemRed
    return _axeContainer(filledWith: label)
}

/// Resolves a relative pointer of the Swift ABI. The low bit marks an indirect one.
private func _axeRelative(_ p: UnsafeRawPointer) -> UnsafeRawPointer? {
    let offset = p.load(as: Int32.self)
    guard offset != 0 else { return nil }
    let target = p + Int(offset & ~1)
    return offset & 1 == 1 ? target.load(as: UnsafeRawPointer?.self) : target
}

/// Finds the expansion of the #Preview through the protocol conformance records that the
/// compiler emits into this image.
@available(iOS 17.0, *)
private func _axePreviewRegistry() -> (any DeveloperToolsSupport.PreviewRegistry.Type)? {
    let header = #dsohandle.assumingMemoryBound(to: mach_header_64.self)
    var size: UInt = 0
    guard let records = getsectiondata(header, "__TEXT", "__swift5_proto", &size) else { return nil }
    for i in 0..<Int(size) / 4 {
        // Conformance descriptor: protocol, conforming type, witness table, flags (4 bytes each).
        guard let conformance = _axeRelative(UnsafeRawPointer(records) + i * 4),
            let proto = _axeRelative(conformance)
        else { continue }
        // Context descriptor: flags, parent, name, metadata accessor (4 bytes each).
        let name = proto + 8
        let nameChars = (name + Int(name.load(as: Int32.self))).assumingMemoryBound(to: CChar.self)
        guard String(cString: nameChars) == "PreviewRegistry" else { continue }
        let typeKind = ((conformance + 12).load(as: UInt32.self) >> 3) & 7
        guard typeKind == 0 else { continue }  // 0: direct reference to a type descriptor
        let type = conformance + 4 + Int((conformance + 4).load(as: Int32.self))
        let accessor = type + 12
        typealias MetadataAccessor = @convention(c) (Int) -> UnsafeRawPointer
        let function = unsafeBitCast(
            accessor + Int(accessor.load(as: Int32.self)), to: MetadataAccessor.self)
        let metadata = unsafeBitCast(function(0), to: Any.Type.self)
        if let registry = metadata as? any DeveloperToolsSupport.PreviewRegistry.Type { return registry }
    }
    return nil
}

/// Shows the preview. The loader calls this on the main thread, passes the result on to axe
/// and frees it: "OK", "OK:<warning>" or "PREVIEW_ERR:<why the preview cannot be shown>".
@_cdecl("axe_preview_refresh")
public func _axePreviewRefresh() -> UnsafeMutablePointer<CChar>? {
    guard #available(iOS 17.0, *) else {
        return strdup("PREVIEW_ERR:#Preview needs a simulator with iOS 17 or later")
    }
    return strdup(MainActor.assumeIsolated { _axeShowPreview() })
}

@available(iOS 17.0, *)
@MainActor
private func _axeShowPreview() -> String {
    let screen: UIViewController
    var reply = "OK"
    do {
        guard let registry = _axePreviewRegistry() else {
            throw _AxePreviewError(description: "the compiled #Preview was not found")
        }
        let preview = try registry.makePreview()
        screen = preview.makeViewController()
        if let warning = preview.warning { reply += ":" + warning }
    } catch {
        // Shown on screen too, so that the app's own UI is never mistaken for the preview.
        let message = String(describing: error)
        screen = _axeErrorScreen(message)
        reply = "PREVIEW_ERR:" + message
    }
    for scene in UIApplication.shared.connectedScenes {
        guard let window = (scene as? UIWindowScene)?.windows.first else { continue }
        window.rootViewController = screen
        window.makeKeyAndVisible()
        // SwiftUI evaluates the views in the next layout pass. Run it now, because most
        // crashes of a preview happen there, and axe must not be told "OK" before them.
        CATransaction.flush()
        return reply
    }
    return "PREVIEW_ERR:the app has no window to show the preview in"
}

private struct _AxePreviewError: Error, CustomStringConvertible {
    let description: String
}
