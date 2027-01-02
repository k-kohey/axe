import Testing

@testable import AxeParserCore

// MARK: - Helper

extension MemberSource {
  /// The body of a member without accessors.
  fileprivate var source: String { bodies[0].source }
  fileprivate var bodyLine: Int32 { bodies[0].line }
}

/// Whether the edit changes the skeleton, so that it needs a rebuild.
private func skeletonChanges(from source: String, replacing old: String, with new: String) -> Bool {
  let edited = source.replacing(old, with: new)
  return SwiftAnalyzer(source: source).analyze().skeletonHash
    != SwiftAnalyzer(source: edited).analyze().skeletonHash
}

extension ParseResult {
  fileprivate func memberSources(forType typeName: String) -> [MemberSource] {
    memberSources.filter { $0.typeName == typeName }
  }

  fileprivate func properties(forType typeName: String) -> [MemberSource] {
    memberSources.filter { $0.typeName == typeName && $0.kind == .property }
  }

  fileprivate func methods(forType typeName: String) -> [MemberSource] {
    memberSources.filter { $0.typeName == typeName && $0.kind == .method }
  }
}

@Suite("MemberSource extraction — properties")
struct PropertyExtractionTests {
  @Test("Computed property body is extracted")
  func computedPropertyBody() {
    let source = """
      import SwiftUI

      struct HogeView: View {
          var body: some View {
              Text("Hello")
                  .padding()
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let props = result.properties(forType: "HogeView")

    #expect(props.count == 1)
    #expect(props[0].name == "body")
    #expect(props[0].typeExpr == "some View")
    #expect(props[0].bodyLine == Int32(5))
    #expect(props[0].source.contains("Text"))
  }

  @Test("Multiple computed properties")
  func multipleComputedProperties() {
    let source = """
      import SwiftUI

      struct HogeView: View {
          var backgroundColor: Color {
              Color.blue
          }
          var body: some View {
              Text("Hello")
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let props = result.properties(forType: "HogeView")

    #expect(props.count == 2)
    #expect(props[0].name == "backgroundColor")
    #expect(props[0].typeExpr == "Color")
    #expect(props[1].name == "body")
  }

  @Test("Single-line computed property")
  func singleLineComputed() {
    let source = """
      struct HogeModel {
          var items: [String]
          var count: Int { items.count }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let props = result.properties(forType: "HogeModel")

    #expect(props.count == 1)
    #expect(props[0].name == "count")
    #expect(props[0].source == "items.count")
  }

  @Test("Stored properties are not extracted (no accessor block)")
  func storedPropertiesSkipped() {
    let source = """
      struct HogeView: View {
          @State var count = 0
          let title: String

          var body: some View {
              Text(title)
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let props = result.properties(forType: "HogeView")

    #expect(props.count == 1)
    #expect(props[0].name == "body")
  }

  @Test("Properties with observers are stored")
  func observedPropertiesSkipped() {
    let source = """
      struct HogeModel {
          var value = 0 { didSet { print(oldValue) } }
          var other = 0 {
              willSet { print(newValue) }
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.memberSources.isEmpty)
  }

  @Test("Line number uses var keyword position")
  func lineNumberIsVarKeyword() {
    let source = """
      struct HogeView: View {
          var body: some View {
              Text("Hello")
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let props = result.properties(forType: "HogeView")

    // var keyword is on line 2
    #expect(props[0].line == Int32(2))
  }
}

@Suite("MemberSource extraction — methods")
struct MethodExtractionTests {
  @Test("Method with parameters")
  func methodWithParams() {
    let source = """
      struct HogeView: View {
          var body: some View { Text("") }

          func greet(name: String) -> String {
              return "Hello, \\(name)"
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let methods = result.methods(forType: "HogeView")

    #expect(methods.count == 1)
    #expect(methods[0].name == "greet")
    #expect(methods[0].selector == "greet(name:)")
    #expect(methods[0].signature == "(name: String) -> String")
    #expect(methods[0].source.contains("return"))
  }

  @Test("Method without parameters")
  func methodNoParams() {
    let source = """
      struct V: View {
          var body: some View { Text("") }
          func refresh() {
              print("refreshing")
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let methods = result.methods(forType: "V")

    #expect(methods.count == 1)
    #expect(methods[0].selector == "refresh()")
    #expect(methods[0].signature == "()")
  }

  @Test("Underscore labels in selector")
  func underscoreLabels() {
    let source = """
      struct V: View {
          var body: some View { Text("") }
          func add(_ a: Int, _ b: Int) -> Int { a + b }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.methods(forType: "V")[0].selector == "add(_:_:)")
  }

  @Test("Async throws method")
  func asyncThrows() {
    let source = """
      struct V: View {
          var body: some View { Text("") }
          func fetch() async throws -> Data { Data() }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.methods(forType: "V")[0].signature == "() async throws -> Data")
  }

  @Test("Line number uses func keyword position")
  func lineNumberIsFuncKeyword() {
    let source = """
      struct V {
          func greet() {
              print("hi")
          }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let methods = result.methods(forType: "V")
    // func keyword is on line 2
    #expect(methods[0].line == Int32(2))
  }
}

@Suite("Members that a thunk cannot replace")
struct UnreplaceableMemberTests {
  @Test(
    "They are reported without their code, which is part of the skeleton",
    arguments: [
      "struct Hoge { var value: Int { _read { yield 1 } } }",
      "struct Hoge { var value: Int { get { 1 } _modify { yield &other } } }",
      "struct Hoge { var value: Int { @inlinable get { 1 } } }",
      "struct Hoge { @inlinable var value: Int { 1 } }",
      "struct Hoge { @inlinable func value() -> Int { 1 } }",
      "struct Hoge { @_transparent func value() -> Int { 1 } }",
      "struct Hoge { subscript() -> Int { 1 } }",
      "struct Hoge { static func + (a: Hoge, b: Hoge) -> Int { 1 } }",
      "@_cdecl(\"hoge\") func value() -> Int { 1 }",
      "@c(hoge) func value() -> Int { 1 }",
      "func < (a: Hoge, b: Hoge) -> Int { 1 }",
    ])
  func reported(source: String) {
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.map(\.unreplaceable) == [true])
    #expect(members.allSatisfy { $0.bodies.isEmpty })
    #expect(skeletonChanges(from: source, replacing: "1", with: "2"))
  }

  @Test(
    "Opaque types whose replacement has no effect, or can crash the app",
    arguments: [
      "struct Hoge { var value: Group<some View> { 1 } }",
      "struct Hoge { var value: [some View] { 1 } }",
      "struct Hoge { var value: (Int, [some View])? { 1 } }",
      "struct Hoge { var value: some Collection<some View> { 1 } }",
      "struct Hoge { func value() -> Group<some View> { 1 } }",
      "struct Hoge { static var value: Group<some View> { 1 } }",
      "struct Hoge { static var value: some Shape { 1 } }",
      "struct Hoge { func value<T>() -> some Shape { 1 } }",
      "struct Hoge { subscript(a: Int) -> some Shape { 1 } }",
      "struct Hoge { subscript<T>(a: T) -> some View { 1 } }",
      "var value: some Shape { 1 }",
      "func value() -> some Shape { 1 }",
    ])
  func opaqueTypes(source: String) {
    #expect(SwiftAnalyzer(source: source).analyze().memberSources.map(\.unreplaceable) == [true])
    #expect(skeletonChanges(from: source, replacing: "1", with: "2"))
  }

  @Test(
    "Opaque types that can be replaced",
    arguments: [
      "struct Hoge { var value: some Shape { 1 } }",
      "struct Hoge { var value: (some View, (some Shape)?) { 1 } }",
      "struct Hoge { func value() -> some ToolbarContent { 1 } }",
      "struct Hoge { func value(_ a: [some View]) -> Int { 1 } }",
      "struct Hoge { func value<T>() -> some View { 1 } }",
      "struct Hoge { static var value: some View { 1 } }",
      "struct Hoge { subscript(a: Int) -> some View { 1 } }",
      "func value() -> some SwiftUI.View { 1 }",
    ])
  func replaceableOpaqueTypes(source: String) {
    #expect(SwiftAnalyzer(source: source).analyze().memberSources.map(\.unreplaceable) == [false])
    #expect(!skeletonChanges(from: source, replacing: "1", with: "2"))
  }

  @Test("Members that use a type which only the enclosing type declares")
  func enclosingScope() {
    let source = """
      struct Hoge {
          enum Tab {
              case home
              static var initial: Tab { .home }
              static var second: Self { .home }
              var full: Hoge.Tab { self }
              var size: Int { Size.zero }
              struct Inner { var tab: Int { Tab.home.size } }
          }
          typealias Size = Int
          var tab: Tab { Tab.home }
      }
      extension Hoge.Tab { var other: Int { Size.zero } }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(
      members.filter(\.unreplaceable).map { "\($0.typeName).\($0.name)" }
        == ["Hoge.Tab.initial", "Hoge.Tab.size", "Hoge.Tab.Inner.tab"])
    // An edit that starts to use such a type needs a rebuild.
    #expect(skeletonChanges(from: source, replacing: "{ self }", with: "{ Tab.home }"))
  }

  @Test("Protocol requirements are reported, too")
  func protocolRequirements() {
    let source = """
      protocol Hoge {
          var title: String { get }
          func greet() -> Int
      }
      extension Hoge {
          var title: String { "a" }
          func greet() -> Int { 1 }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.map(\.typeName) == ["Hoge", "Hoge", "Hoge", "Hoge"])
    #expect(members.map(\.name) == ["title", "greet", "title", "greet"])
    #expect(members.map(\.unreplaceable) == [true, true, false, false])
  }

  @Test(
    "Initializers and stored properties are not reported",
    arguments: [
      "struct Hoge { init() { print(1) } }",
      "class Hoge { deinit { print(1) } }",
      "struct Hoge { static var value = 0 { didSet { print(1) } } }",
      "struct Hoge { static let value = 1 }",
      "var value = 0 { willSet { print(1) } }",
      "let value = { func local() -> Int { 1 }; return local() }()",
    ])
  func notReported(source: String) {
    #expect(SwiftAnalyzer(source: source).analyze().memberSources.isEmpty)
    #expect(skeletonChanges(from: source, replacing: "1", with: "2"))
  }
}

@Suite("MemberSource extraction — kinds of members")
struct MemberKindTests {
  @Test("Explicit accessors have a body each")
  func accessors() {
    let source = """
      struct Hoge {
          var title: String {
              get { "a" }
              nonmutating set(text) {
                  store(text)
              }
          }
          subscript(index: Int) -> Int { set { store(newValue) } get async throws { 1 } }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.map(\.name) == ["title", "subscript"])
    #expect(
      members.map { $0.bodies.map(\.accessor) } == [
        ["get", "nonmutating set(text)"], ["set", "get async throws"],
      ])
    #expect(members[0].bodies.map(\.line) == [3, 5])
    #expect(members[0].bodies.map(\.endLine) == [3, 6])
    #expect(members[0].bodies.map(\.source) == ["\"a\"", "            store(text)"])
    #expect(members[1].bodies.map(\.source) == ["store(newValue)", "1"])
  }

  @Test("Only the code of accessors can change without a rebuild")
  func accessorSkeleton() {
    let source = "struct Hoge { var a: Int { get { 1 } set { b = newValue } } }"

    #expect(!skeletonChanges(from: source, replacing: "1", with: "2"))
    #expect(!skeletonChanges(from: source, replacing: "b = newValue", with: ""))
    #expect(skeletonChanges(from: source, replacing: " set { b = newValue }", with: ""))
    #expect(skeletonChanges(from: source, replacing: "set {", with: "set(c) {"))
    #expect(skeletonChanges(from: source, replacing: "set {", with: "nonmutating set {"))
  }

  @Test("A body without code is that of a getter")
  func emptyBody() {
    let members = SwiftAnalyzer(source: "struct Hoge { @ViewBuilder var a: some View { } }")
      .analyze().memberSources

    #expect(members.map(\.unreplaceable) == [false])
    #expect(members[0].bodies.map(\.accessor) == [""])
  }

  @Test("Static members keep their keyword")
  func staticMembers() {
    let source = """
      class Hoge {
          static var a: Int { 1 }
          override class var b: Int { 1 }
          @MainActor public static func c() {}
          class func d() {}
          static subscript(i: Int) -> Int { 1 }
          func e() {}
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.map(\.isStatic) == [true, true, true, true, true, false])
    #expect(members.map(\.modifiers) == ["static", "class", "static", "class", "static", ""])
  }

  @Test("Generic parameters are part of the signature")
  func genericMethods() {
    let source = """
      struct Hoge {
          func a<T: View, each U>(_ t: T, u: repeat each U) async -> T where T: Equatable { t }
      }
      """
    let member = SwiftAnalyzer(source: source).analyze().memberSources[0]

    #expect(member.selector == "a(_:u:)")
    #expect(
      member.signature
        == "<T: View, each U>(_ t: T, u: repeat each U) async -> T where T: Equatable")
  }

  @Test("The replacement of a subscript has another label")
  func subscripts() {
    let source = """
      struct Hoge {
          subscript(i: Int) -> Int { 1 }
          subscript(_ i: Int, j: Int) -> Int { 1 }
          subscript(k key: Int, default value: Int) -> Int { 1 }
          subscript<T>(`in` key: T) -> Int where T: Hashable { 1 }
          subscript(
              // comment
              a: Int...
          ) -> Int { 1 }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.allSatisfy { $0.kind == .subscript && $0.name == "subscript" })
    #expect(
      members.map(\.selector) == [
        "subscript(_:)", "subscript(_:_:)", "subscript(k:default:)", "subscript(`in`:)",
        "subscript(_:)",
      ])
    #expect(
      members.map(\.signature) == [
        "(__preview__ i: Int) -> Int",
        "(__preview__ i: Int, j: Int) -> Int",
        "(__preview__k key: Int, default value: Int) -> Int",
        "<T>(__preview__in key: T) -> Int where T: Hashable",
        "(\n        // comment\n        __preview__ a: Int...\n    ) -> Int",
      ])
  }

  @Test("Functions and variables at the top level have no type")
  func topLevel() {
    let source = """
      @ViewBuilder @available(iOS 18, *) @inline(never) public func row() -> some View { Text("a") }
      @MainActor private var size: Int { 1 }
      #if DEBUG
      func debug() {}
      #endif
      struct Hoge { @ViewBuilder var body: some View { Text("a") } }
      #Preview {
          func local() {}
          return Hoge()
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.map(\.typeName) == ["", "", "", "Hoge"])
    #expect(members.map(\.kind) == [.method, .property, .method, .property])
    #expect(members.map(\.name) == ["row", "size", "debug", "body"])
    // Result builders are only inferred for the members of a type.
    #expect(
      members.map(\.modifiers) == ["@ViewBuilder @available(iOS 18, *)", "@MainActor", "", ""])
  }
}

@Suite("MemberSource extraction — type context")
struct TypeContextTests {
  @Test("Extension members get extension type name")
  func extensionTypeName() {
    let source = """
      struct HogeView: View {
          var body: some View { Text("") }
      }

      extension HogeView {
          var subtitle: String { "sub" }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    let allProps = result.memberSources.filter { $0.kind == .property }

    #expect(allProps.count == 2)
    #expect(allProps[0].typeName == "HogeView")
    #expect(allProps[1].typeName == "HogeView")
  }

  @Test("Nested type members get nested type name")
  func nestedTypeName() {
    let source = """
      struct Outer {
          struct Inner {
              var computed: String { "hello" }
          }
          var outerProp: Int { 42 }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()

    let innerProps = result.properties(forType: "Outer.Inner")
    let outerProps = result.properties(forType: "Outer")

    #expect(innerProps.count == 1)
    #expect(innerProps[0].name == "computed")
    #expect(outerProps.count == 1)
    #expect(outerProps[0].name == "outerProp")
  }

  @Test("Multiple types in same file")
  func multipleTypes() {
    let source = """
      struct FugaView: View {
          var body: some View { Text("a") }
      }
      struct PiyoView: View {
          var body: some View { Text("b") }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()

    #expect(result.properties(forType: "FugaView").count == 1)
    #expect(result.properties(forType: "PiyoView").count == 1)
  }

  @Test("Actor type members")
  func actorMembers() {
    let source = """
      actor HogeManager {
          var status: String { "ready" }
          func fetch() { print("fetching") }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()

    #expect(result.properties(forType: "HogeManager").count == 1)
    #expect(result.methods(forType: "HogeManager").count == 1)
  }
}

@Suite("Import parsing")
struct ImportParsingTests {
  @Test("Extracts non-SwiftUI imports")
  func importsExcludeSwiftUI() {
    let source = """
      import SwiftUI
      import SomeFramework
      import Foundation
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.imports == ["import SomeFramework", "import Foundation"])
  }

  @Test("No imports when only SwiftUI")
  func onlySwiftUI() {
    let source = """
      import SwiftUI
      struct V: View { var body: some View { Text("") } }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.imports.isEmpty)
  }
}

@Suite("#Preview parsing")
struct PreviewParsingTests {
  @Test("Unnamed preview")
  func unnamedPreview() {
    let source = """
      struct V: View { var body: some View { Text("") } }

      #Preview {
          V()
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()

    #expect(result.previews.count == 1)
    #expect(result.previews[0].title == "")
    #expect(result.previews[0].source.contains("V()"))
  }

  @Test("Named preview")
  func namedPreview() {
    let source = """
      #Preview("Dark Mode") {
          Text("Hi")
              .preferredColorScheme(.dark)
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()

    #expect(result.previews.count == 1)
    #expect(result.previews[0].title == "Dark Mode")
  }

  @Test("Multiple previews")
  func multiplePreviews() {
    let source = """
      #Preview("Light") { Text("A") }
      #Preview("Dark") { Text("B") }
      """
    let result = SwiftAnalyzer(source: source).analyze()

    #expect(result.previews.count == 2)
    #expect(result.previews[0].title == "Light")
    #expect(result.previews[1].title == "Dark")
  }
}

@Suite("Skeleton hash")
struct SkeletonHashTests {
  @Test("Body-only change produces same hash")
  func bodyOnlyChange() {
    let base = """
      struct V: View {
          var body: some View { Text("Hello") }
      }
      #Preview { V() }
      """
    let modified = """
      struct V: View {
          var body: some View { Text("World").foregroundColor(.red) }
      }
      #Preview { V() }
      """
    let hash1 = SwiftAnalyzer(source: base).analyze().skeletonHash
    let hash2 = SwiftAnalyzer(source: modified).analyze().skeletonHash
    #expect(hash1 == hash2)
  }

  @Test("Import addition changes hash")
  func importChangesHash() {
    let base = """
      import SwiftUI
      struct V: View { var body: some View { Text("") } }
      """
    let modified = """
      import SwiftUI
      import SomeFramework
      struct V: View { var body: some View { Text("") } }
      """
    let hash1 = SwiftAnalyzer(source: base).analyze().skeletonHash
    let hash2 = SwiftAnalyzer(source: modified).analyze().skeletonHash
    #expect(hash1 != hash2)
  }

  @Test("Stored property addition changes hash")
  func storedPropertyChangesHash() {
    let base = """
      struct V: View { var body: some View { Text("") } }
      """
    let modified = """
      struct V: View {
          @State var count = 0
          var body: some View { Text("") }
      }
      """
    let hash1 = SwiftAnalyzer(source: base).analyze().skeletonHash
    let hash2 = SwiftAnalyzer(source: modified).analyze().skeletonHash
    #expect(hash1 != hash2)
  }

  @Test("Method body change produces same hash")
  func methodBodyChange() {
    let base = """
      struct V {
          func greet(name: String) -> String { return "Hello, \\(name)" }
      }
      """
    let modified = """
      struct V {
          func greet(name: String) -> String { return "Hi, \\(name)!" }
      }
      """
    let hash1 = SwiftAnalyzer(source: base).analyze().skeletonHash
    let hash2 = SwiftAnalyzer(source: modified).analyze().skeletonHash
    #expect(hash1 == hash2)
  }

  @Test("Method signature change changes hash")
  func methodSignatureChange() {
    let base = """
      struct V {
          func greet(name: String) -> String { return "Hello" }
      }
      """
    let modified = """
      struct V {
          func greet(name: String, loud: Bool) -> String { return "Hello" }
      }
      """
    let hash1 = SwiftAnalyzer(source: base).analyze().skeletonHash
    let hash2 = SwiftAnalyzer(source: modified).analyze().skeletonHash
    #expect(hash1 != hash2)
  }

  @Test("Comment-only change produces same hash")
  func commentOnlyChange() {
    let base = """
      struct V: View { var body: some View { Text("") } }
      """
    let modified = """
      // A new comment
      struct V: View { var body: some View { Text("") } }
      """
    let hash1 = SwiftAnalyzer(source: base).analyze().skeletonHash
    let hash2 = SwiftAnalyzer(source: modified).analyze().skeletonHash
    #expect(hash1 == hash2)
  }
}

@Suite("Type access level extraction")
struct TypeAccessLevelTests {
  @Test("Default access level is internal")
  func defaultInternal() {
    let source = """
      struct HogeView: View {
          var body: some View { Text("") }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.typeAccessLevels["HogeView"] == "internal")
  }

  @Test("Private struct")
  func privateStruct() {
    let source = """
      private struct DataFormatter {
          var formatted: String { "ok" }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.typeAccessLevels["DataFormatter"] == "private")
  }

  @Test("Fileprivate class")
  func fileprivateClass() {
    let source = """
      fileprivate class HogeHelper {
          func help() { print("help") }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.typeAccessLevels["HogeHelper"] == "fileprivate")
  }

  @Test("Public enum")
  func publicEnum() {
    let source = """
      public enum HogeKind {
          var label: String { "kind" }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.typeAccessLevels["HogeKind"] == "public")
  }

  @Test("Actor access level")
  func actorAccessLevel() {
    let source = """
      private actor HogeManager {
          var status: String { "ready" }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.typeAccessLevels["HogeManager"] == "private")
  }

  @Test("Nested type gets qualified name as key")
  func nestedTypeKey() {
    let source = """
      struct Outer {
          private struct Inner {
              var computed: String { "hello" }
          }
          var prop: Int { 42 }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.typeAccessLevels["Outer"] == "internal")
    #expect(result.typeAccessLevels["Outer.Inner"] == "private")
  }

  @Test("Extension does not override type access level")
  func extensionDoesNotOverride() {
    let source = """
      private struct HogeModel {
          var computed: String { "hello" }
      }

      extension HogeModel {
          var another: String { "world" }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    // The type declaration's access level should be preserved.
    #expect(result.typeAccessLevels["HogeModel"] == "private")
  }

  @Test("Multiple types with different access levels")
  func multipleTypes() {
    let source = """
      public struct PublicView: View {
          var body: some View { Text("") }
      }
      private struct PrivateHelper {
          var value: String { "ok" }
      }
      struct InternalModel {
          var data: String { "data" }
      }
      """
    let result = SwiftAnalyzer(source: source).analyze()
    #expect(result.typeAccessLevels["PublicView"] == "public")
    #expect(result.typeAccessLevels["PrivateHelper"] == "private")
    #expect(result.typeAccessLevels["InternalModel"] == "internal")
  }
}

@Suite("Crash regression")
struct CrashRegressionTests {
  @Test("File ending without trailing newline")
  func noTrailingNewline() {
    let source =
      "import SwiftUI\n\nlet hoge = \"bbbb\"\n\nstruct HogeView: View {\n    var body: some View {\n        Text(\"Hあaaaあああああ\")\n            .font(.largeTitle)\n            .background(.red)\n    }\n}\n\n#Preview {\n    HogeView()\n}\n\n#Preview {\n    Text(\"bっっｃbb\")\n}"
    let result = SwiftAnalyzer(source: source).analyze()

    #expect(result.properties(forType: "HogeView").count == 1)
    #expect(result.previews.count == 2)
    #expect(result.previews[0].source.contains("HogeView()"))
  }
}

@Suite("MemberSource extraction — replacement context")
struct ReplacementContextTests {
  @Test("Modifiers and attributes the replacement must repeat are kept")
  func modifiers() {
    let source = """
      struct Hoge {
          @discardableResult public mutating func bump() -> Int { 1 }
          @available(
              iOS 18, *
          )
          private var fuga: Int { 1 }
          @Sendable @MainActor func load() async {}
          public nonisolated func name() -> String { "a" }
          nonisolated(nonsending) func store() async {}
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(
      members.map(\.modifiers) == [
        "mutating", "@available(iOS 18, *)", "@Sendable", "nonisolated", "nonisolated(nonsending)",
      ])
  }

  @Test("Availability and requirements of enclosing declarations are kept")
  func enclosingContext() {
    let source = """
      @available(iOS 17, *)
      extension Card where Content == Text, Footer: View {
          @available(iOS 18, *)
          struct Badge {
              var title: String { "a" }
          }
      }
      struct Plain {
          var title: String { "b" }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members[0].typeName == "Card.Badge")
    #expect(members[0].contextAttributes == "@available(iOS 17, *) @available(iOS 18, *)")
    #expect(members[0].contextRequirements == "Content == Text, Footer: View")
    #expect(members[1].contextAttributes.isEmpty)
    #expect(members[1].contextRequirements.isEmpty)
  }

  @Test("The isolation of the enclosing declaration is kept")
  func enclosingIsolation() {
    let source = """
      nonisolated extension Hoge {
          var title: String { "a" }
          struct Badge {
              var title: String { "b" }
          }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.map(\.contextAttributes) == ["nonisolated", ""])
  }

  @Test("A method's where clause is part of its signature")
  func methodWhereClause() {
    let source = """
      struct Box<T> {
          func same(_ other: T) -> Bool where T: Equatable { true }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members[0].signature == "(_ other: T) -> Bool where T: Equatable")
  }

  @Test("Code sharing a line with the braces is part of the body")
  func codeOnBraceLines() {
    let source = """
      enum Hoge {
          case a
          var title: String { switch self {
              case .a: "a"
          } }
      }
      """
    let member = SwiftAnalyzer(source: source).analyze().memberSources[0]

    #expect(member.bodyLine == 3)
    #expect(member.source == "switch self {\n        case .a: \"a\"\n    }")
  }

  @Test("Declarations local to a body are not members")
  func localDeclarationsIgnored() {
    let source = """
      struct Hoge {
          lazy var stored: Int = {
              func local() -> Int { 1 }
              return local()
          }()
          var title: String {
              struct Local { var text: String { "a" } }
              func helper() -> String { Local().text }
              return helper()
          }
      }
      func free() {
          struct Inner { var x: Int { 1 } }
      }
      """
    let members = SwiftAnalyzer(source: source).analyze().memberSources

    #expect(members.map(\.name) == ["title", "free"])
  }
}

@Suite("Windows line endings")
struct WindowsLineEndingTests {
  @Test("Members and previews are at the same lines as with Unix line endings")
  func sameLines() {
    let unix = """
      import SwiftUI

      struct HogeView: View {
          let title: String

          var body: some View {
              Text(title)
                  .padding()
          }

          func greet() -> String {
              "hello"
          }
      }

      #Preview {
          HogeView(title: "a")
      }
      """
    let expected = SwiftAnalyzer(source: unix).analyze()
    let actual = SwiftAnalyzer(source: unix.replacing("\n", with: "\r\n")).analyze()

    #expect(actual.memberSources.map(\.line) == [6, 11])
    #expect(actual.memberSources.map(\.bodyLine) == expected.memberSources.map(\.bodyLine))
    #expect(
      actual.memberSources.map { $0.source.replacing("\r\n", with: "\n") }
        == expected.memberSources.map(\.source))
    #expect(actual.previews.map(\.startLine) == expected.previews.map(\.startLine))
    #expect(
      actual.previews.map { $0.source.replacing("\r\n", with: "\n") }
        == expected.previews.map(\.source))
  }
}
