import SwiftParser
import SwiftSyntax
import Testing

@testable import AxeParserCore

@Suite("ImportCollector")
struct ImportCollectorTests {
  @Test("Excludes SwiftUI and collects other imports")
  func excludesSwiftUI() {
    let source = """
      import SwiftUI
      import MapKit
      import Foundation
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(collector.imports == ["import MapKit", "import Foundation"])
  }

  @Test("SwiftUI only returns empty")
  func swiftUIOnlyReturnsEmpty() {
    let source = """
      import SwiftUI
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(collector.imports.isEmpty)
  }

  @Test("Submodule import is collected correctly")
  func submoduleImport() {
    let source = """
      import SwiftUI
      import Foundation.NSObject
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(collector.imports.count == 1)
    #expect(collector.imports[0].contains("Foundation.NSObject"))
  }

  @Test("No imports returns empty")
  func noImportsReturnsEmpty() {
    let source = """
      struct HogeView {
          var body: some View { Text("") }
      }
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(collector.imports.isEmpty)
  }

  @Test("#if canImport imports are collected in conditional form")
  func canImportCollected() {
    let source = """
      import SwiftUI
      import Foundation
      #if canImport(MapKit)
      import MapKit
      #endif
      #if canImport(AppKit)
      import AppKit
      #elseif canImport(UIKit)
      import UIKit
      #endif
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(
      collector.imports == [
        "import Foundation",
        "#if canImport(MapKit)\nimport MapKit\n#endif",
        "#if canImport(AppKit)\nimport AppKit\n#elseif canImport(UIKit)\nimport UIKit\n#endif",
      ])
  }

  @Test("Imports keep whatever condition they are under")
  func otherConditionsCollected() {
    let source = """
      import SwiftUI
      import Foundation
      #if os(iOS)
      import UIKit
      #endif
      #if DEBUG && canImport(OSLog)
      import OSLog
      #else
      import os
      #endif
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(
      collector.imports == [
        "import Foundation",
        "#if os(iOS)\nimport UIKit\n#endif",
        "#if DEBUG && canImport(OSLog)\nimport OSLog\n#else\nimport os\n#endif",
      ])
  }

  @Test("Clauses without imports are kept so that the chain selects the same branch")
  func clauseWithoutImportKept() {
    let source = """
      #if os(macOS)
      let sentinel = 1
      #elseif canImport(UIKit)
      import UIKit
      #endif
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(
      collector.imports == ["#if os(macOS)\n#elseif canImport(UIKit)\nimport UIKit\n#endif"])
  }

  @Test("Nested conditional imports are collected")
  func nestedConditionsCollected() {
    let source = """
      #if canImport(UIKit)
      #if DEBUG
      import OSLog
      #endif
      import UIKit
      #endif
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(
      collector.imports == [
        "#if canImport(UIKit)\n#if DEBUG\nimport OSLog\n#endif\nimport UIKit\n#endif"
      ])
  }

  @Test("Conditional blocks without imports are ignored")
  func blockWithoutImportsIgnored() {
    let source = """
      #if canImport(SwiftUI)
      import SwiftUI
      #endif
      #if DEBUG
      let sentinel = 1
      #endif
      """
    let tree = Parser.parse(source: source)
    let collector = ImportCollector()
    collector.walk(tree)

    #expect(collector.imports.isEmpty)
  }
}
