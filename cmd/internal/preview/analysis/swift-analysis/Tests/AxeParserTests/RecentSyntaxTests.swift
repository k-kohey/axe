import Testing

@testable import AxeParserCore

/// Code that an older swift-syntax does not understand. The compiler accepts it, so that nothing
/// tells the user why hot reload, or even the preview, is missing. The thunk tests in Go compile
/// most of this with the real compiler.
///
/// When Swift gets new syntax, add it here first. If a test fails, swift-syntax has to be updated.
struct RecentSyntax: CustomTestStringConvertible {
  let swift: String
  let name: String
  let source: String
  /// The members of `source`, by type and selector, with a "!" if a thunk cannot replace them.
  let members: [String]

  var testDescription: String { "Swift \(swift): \(name)" }

  init(_ swift: String, _ name: String, _ source: String, _ members: String...) {
    self.swift = swift
    self.name = name
    self.source = source
    self.members = members
  }

  static let all = [
    RecentSyntax(
      "6.1", "trailing commas",
      "struct Hoge { func add(_ a: Int, _ b: Int,) -> Int { max(a, b,) } }",
      "Hoge.add(_:_:)"),
    RecentSyntax(
      "6.2", "integers as generic parameters",
      """
      struct Hoge<let count: Int> { var size: Int { count } }
      extension Hoge where count == 3 { var isSmall: Bool { true } }
      struct Fuga { var hoge: Hoge<-1> { Hoge() } }
      """,
      "Hoge.size", "Hoge.isSmall", "Fuga.hoge"),
    RecentSyntax(
      "6.2", "raw identifiers",
      """
      struct Hoge {
        var `title of the screen`: String { "a" }
        func `show it`(for name: String) -> String { name }
      }
      struct `Hoge Fuga` { var size: Int { 1 } }
      """,
      "Hoge.`title of the screen`", "Hoge.`show it`(for:)", "`Hoge Fuga`.size"),
    RecentSyntax(
      "6.2", "types of inline arrays",
      "struct Hoge { func first(_ values: [3 of Int]) -> [2 of Int] { [values[0], values[1]] } }",
      "Hoge.first(_:)"),
    RecentSyntax(
      "6.2", "isolation of async functions",
      """
      struct Hoge {
        @concurrent func load() async -> Int { 1 }
        func near(_ action: nonisolated(nonsending) () async -> Int) async -> Int { await action() }
        func far(_ action: @concurrent () async -> Int) async -> Int { await action() }
      }
      """,
      "Hoge.load()", "Hoge.near(_:)", "Hoge.far(_:)"),
    RecentSyntax(
      "6.2", "isolated conformances and deinitializers",
      """
      @MainActor final class Hoge {
        weak let owner: AnyObject? = nil
        isolated deinit { print("a") }
      }
      extension Hoge: @MainActor Fuga { var size: Int { 1 } }
      """,
      "Hoge.size"),
    RecentSyntax(
      "6.2", "unsafe expressions",
      "struct Hoge { var size: Int { unsafe pointer.pointee } }",
      "Hoge.size"),
    RecentSyntax(
      "6.3", "module selectors",
      """
      struct Hoge: SwiftUI::View {
        @SwiftUI::State private var isOn = false
        var label: SwiftUI::Text { SwiftUI::Text("a") }
        func count(_ value: Swift::Int) -> Swift::Int { value }
        var body: some SwiftUI::View { label.SwiftUI::bold() }
        @SwiftUI::ViewBuilder static func row(_ isOn: Bool) -> some SwiftUI::View { Text("a") }
      }
      extension SwiftUI::Text { var hoge: Int { 1 } }
      """,
      "Hoge.label", "Hoge.count(_:)", "Hoge.body", "Hoge.row(_:)", "SwiftUI::Text.hoge"),
    RecentSyntax(
      "6.4", "availability on all systems of Apple",
      """
      @available(anyAppleOS 26.0, *)
      struct Hoge { var size: Int { if #available(anyAppleOS 27.0, *) { 1 } else { 2 } } }
      """,
      "Hoge.size"),
    RecentSyntax(
      "6.4", "trailing closures after types of arrays",
      """
      struct Hoge {
        let stored = [String] { "a" }
        var items: [String] { [String] { "a" } }
      }
      """,
      "Hoge.items"),
    RecentSyntax(
      "6.4", "async defer",
      "struct Hoge { func load() async { defer { await done() }; print(1) } }",
      "Hoge.load()"),
    RecentSyntax(
      "6.4", "suppressed conformances and warnings",
      """
      class Hoge: ~Sendable {
        @diagnose(DeprecatedDeclaration, as: ignored) func old() -> Int { 1 }
      }
      """,
      "Hoge.old()"),
    RecentSyntax(
      "6.5", "defaults of a file",
      """
      default @MainActor
      default @available(iOS 26, *)
      struct Hoge { var size: Int { 1 } }
      """,
      "Hoge.size"),
    RecentSyntax(
      "6.5", "a default without an attribute",
      """
      default nonisolated
      func hoge() -> Int { 1 }
      """,
      ".hoge()"),
  ]
}

@Suite("Recent Swift syntax")
struct RecentSyntaxTests {
  /// Ends up behind each piece of syntax. Code that the parser does not understand can take
  /// everything behind it away, down to the #Preview.
  private static let rest = """

    struct HogeView: View {
      var title: String { "title" }
      var body: some View { Text(title) }
    }

    #Preview("Rest") { HogeView() }
    """

  @Test("Its members and the rest of the file are found", arguments: RecentSyntax.all)
  func members(syntax: RecentSyntax) {
    let result = SwiftAnalyzer(source: "import HogeKit\n" + syntax.source + Self.rest).analyze()
    let members = result.memberSources.map {
      "\($0.typeName).\($0.selector.isEmpty ? $0.name : $0.selector)\($0.unreplaceable ? "!" : "")"
    }

    #expect(members == syntax.members + ["HogeView.title", "HogeView.body"])
    #expect(result.previews.map(\.title) == ["Rest"])
    #expect(result.imports == ["import HogeKit"])
    // swift-syntax 604 skips the defaults of a file, although it finds everything behind them.
    if syntax.swift != "6.5" {
      #expect(result.unreadLine == 0)
    }
  }

  @Test(
    "The first line that the parser does not understand is reported",
    arguments: [
      ("struct Hoge {\n  var size: Int { 1 }\n}\n", 0),
      ("struct Hoge {\n  // a comment\n  var size: Int { 1 + }\n  let = 1\n}\n", 3),
      ("import SwiftUI\n\n}\nstruct Hoge {}\n", 3),
      ("struct Hoge {\r\n  let = 1\r\n}\r\n", 2),
      ("struct Hoge {\n  var size: Int { 1 }\n", 2),
      ("", 0),
    ])
  func unreadLine(source: String, line: Int32) {
    #expect(SwiftAnalyzer(source: source).analyze().unreadLine == line)
  }

  @Test("Signatures are complete")
  func signatures() {
    let source = """
      struct Hoge {
        func count(_ value: Swift::Int) -> Swift::Int { value }
        func run(_ action: nonisolated(nonsending) () async -> Int) async -> Int { await action() }
        func first(_ values: [3 of Int]) -> [2 of Int] { [values[0], values[1]] }
      }
      """
    #expect(
      SwiftAnalyzer(source: source).analyze().memberSources.map(\.signature) == [
        "(_ value: Swift::Int) -> Swift::Int",
        "(_ action: nonisolated(nonsending) () async -> Int) async -> Int",
        "(_ values: [3 of Int]) -> [2 of Int]",
      ])
  }

  @Test("After a module, a name is not that of a type in the enclosing one")
  func moduleSelectorInNestedType() {
    let source = """
      struct Outer {
        struct Text {}
        struct Inner {
          var own: Text { Text() }
          var other: SwiftUI::Text { SwiftUI::Text("a") }
        }
      }
      """
    #expect(
      SwiftAnalyzer(source: source).analyze().memberSources.map(\.unreplaceable) == [true, false])
  }

  @Test("Accessors that lend a value are not taken for the code of a getter")
  func borrowingAccessors() {
    let source = """
      struct Hoge {
        var value: Int { borrow { stored } mutate { &stored } }
        var other: Int { yielding borrow { yield stored } yielding mutate { yield &stored } }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources
    #expect(members.map(\.name) == ["value", "other"])
    #expect(members.allSatisfy { $0.unreplaceable && $0.bodies.isEmpty })
  }
}
