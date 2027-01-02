import ArgumentParser
import AxeAnalysisProto
import Foundation
import IndexStore

@main
struct AxeIndexReader: ParsableCommand {
  static let configuration = CommandConfiguration(
    commandName: "axe-index-reader",
    abstract: "Read Index Store and output type/member/reference data as JSON"
  )

  @Argument(help: "Path to the index store (e.g. DerivedData/Build/Index.noindex/DataStore)")
  var indexStorePath: String

  @Option(name: .long, help: "Project source root to filter files")
  var sourceRoot: String? = nil

  @Option(name: .long, help: "Module to prefer for files that several modules compile")
  var appModule: String? = nil

  func run() throws {
    let result = try readIndexStore(
      indexStorePath: indexStorePath, sourceRoot: sourceRoot, appModule: appModule)

    let json = try result.jsonString()
    print(json)
  }
}

// MARK: - Internal builder types

private struct TypeBuilder {
  let usr: String
  let name: String
  let kind: Int
  let accessLevel: String
  /// Members keyed by USR to deduplicate across multiple Index Store records.
  var membersByUSR: [String: MemberBuilder] = [:]
  let line: Int32
  let column: Int32
}

private struct MemberBuilder {
  let name: String
  let kind: Int
  let accessLevel: String
  let line: Int32
  let column: Int32
  let usr: String
}

/// What belongs to a type but can be spread over the project. Extensions are symbols of their own
/// in the Index Store, so the way from a nested type to the outermost one can lead through several
/// files, and so can that from a type to what it conforms to.
private struct TypeRelations {
  var names: [String: String] = [:]  // type USR → name
  var parents: [String: String] = [:]  // type USR → USR of the enclosing type or extension
  var extendedTypes: [String: String] = [:]  // extension USR → type USR
  var typeFiles: [String: Set<String>] = [:]  // type USR → files that define or extend it
  var definedTypes: Set<String> = []  // USRs of the types that the project defines
  var inheritedTypes: [String: Set<String>] = [:]  // USR of a type or extension → declared names

  /// Returns the name of a type or of the type an extension extends, spelled like in the source
  /// ("Outer.Inner"). Types from outside of the project only have their own name.
  func qualifiedName(of usr: String) -> String? {
    if let extended = extendedTypes[usr] { return qualifiedName(of: extended) }
    guard let name = names[usr] else { return nil }
    guard let parent = parents[usr], let prefix = qualifiedName(of: parent) else { return name }
    return prefix + "." + name
  }

  /// Returns the USR of the type that an extension extends. That of a type stays the same.
  func typeUSR(of usr: String) -> String { extendedTypes[usr] ?? usr }

  /// Returns the superclass and the protocols of each type by its USR, wherever they are declared.
  func inheritedTypesByType() -> [String: Set<String>] {
    var result: [String: Set<String>] = [:]
    for (usr, names) in inheritedTypes {
      result[typeUSR(of: usr), default: []].formUnion(names)
    }
    return result
  }

  /// Returns the files that define or extend one of the types. They are found by USR, because many
  /// types can share a name, such as the nested State of every feature.
  ///
  /// Types from outside of the project are left out: nearly every file uses Color or String, so each
  /// file that extends them would become a dependency of nearly every preview. Their extensions are
  /// found by the members that a file uses, see looseDeclarations.
  func files(of typeUSRs: Set<String>) -> Set<String> {
    typeUSRs.intersection(definedTypes).reduce(into: []) {
      $0.formUnion(typeFiles[$1, default: []])
    }
  }
}

/// Per-file accumulator for Index Store data.
private struct FileAccumulator {
  var types: [String: TypeBuilder] = [:]  // USR → TypeBuilder
  var globalsByUSR: [String: MemberBuilder] = [:]  // functions and variables at the top level
  var referencedTypeNames: Set<String> = []
  var definedTypeNames: Set<String> = []
  /// Types and protocols that the file defines or extends in moduleName. In other modules that
  /// compile it, its own types are different ones.
  var typeUSRs: Set<String> = []
  /// Members, functions, variables and type aliases that the file uses in moduleName, including
  /// those from outside of the project.
  var usedUSRs: Set<String> = []
  var moduleName: String = ""
}

// MARK: - Core logic

/// Returns the units that describe the current source files, with the names of their records.
///
/// Builds never remove units. The store keeps those of deleted files, and those of build settings
/// that are no longer used, such as another architecture. So a file has to exist, and only its
/// newest unit counts. But one build can compile a file several times, for different modules or for
/// different platforms, such as a package that an app shares with its watch app.
///
/// The newest unit can be the wrong one after switching back to a configuration or scheme that
/// uses the same module name, because a build does not touch units that are up to date.
private func currentUnits(
  in store: IndexStore, indexStorePath: String, sourceRoot: String?, appModule: String?
) -> [(unit: UnitReader, recordName: String)] {
  // Compare real paths: one store can mix spellings of the same directory, such as /tmp and
  // /private/tmp for the app and its local packages.
  let resolvedRoot: String? = sourceRoot.map {
    URL(fileURLWithPath: $0).resolvingSymlinksInPath().path
  }
  // The library does not expose the time of a unit. "v5" is the only format that it reads.
  let unitsDirectory = URL(fileURLWithPath: indexStorePath).appendingPathComponent("v5/units")

  var newest: [[String]: (unit: UnitReader, recordName: String, date: Date)] = [:]
  for unit in store.units {
    // Skip system units (SDK frameworks, toolchain modules).
    if unit.isSystem { continue }

    let mainFile = unit.mainFile
    guard !mainFile.isEmpty else { continue }

    // If sourceRoot is specified, only include files under it.
    let resolvedMain = URL(fileURLWithPath: mainFile).resolvingSymlinksInPath().path
    if let resolvedRoot, !resolvedMain.hasPrefix(resolvedRoot) { continue }

    guard FileManager.default.fileExists(atPath: resolvedMain) else { continue }
    guard let recordName = unit.recordName else { continue }

    let unitFile = unitsDirectory.appendingPathComponent(unit.name)
    let date =
      (try? unitFile.resourceValues(forKeys: [.contentModificationDateKey]))?
      .contentModificationDate ?? .distantPast
    // The first unit of a file decides its module. An app and its widget can share a file, and only
    // the module of the app exists in the process that shows the preview.
    let rank = unit.moduleName == appModule ? "0" : "1"
    let key = [resolvedMain, rank, unit.moduleName, platform(ofTarget: unit.target)]
    if let known = newest[key], known.date >= date { continue }
    newest[key] = (unit, recordName, date)
  }
  // Sorted, because the first definition of a type name wins in the type → file map.
  return newest.sorted { $0.key.lexicographicallyPrecedes($1.key) }
    .map { ($0.value.unit, $0.value.recordName) }
}

/// Returns the modules that exist in the process of the app: its own one and those that it imports,
/// directly or through other modules. Widgets, watch apps and tests can extend the types of a
/// package or of the app, too, but the app does not import them.
private func modules(
  importedBy appModule: String, in units: [(unit: UnitReader, recordName: String)]
) -> Set<String> {
  var imports: [String: Set<String>] = [:]
  for (unit, _) in units {
    // swift-format-ignore: ReplaceForEachWithForLoop
    unit.forEach { (dependency: UnitDependency) in
      if dependency.kind == .unit, !dependency.isSystem {
        imports[unit.moduleName, default: []].insert(dependency.moduleName)
      }
    }
  }
  var found: Set<String> = [appModule]
  var queue = [appModule]
  while let module = queue.popLast() {
    queue += imports[module, default: []].filter { found.insert($0).inserted }
  }
  return found
}

/// Returns a target triple without architecture and version: "arm64-apple-ios17.0-simulator" is
/// "apple-ios-simulator".
private func platform(ofTarget target: String) -> String {
  target.split(separator: "-").dropFirst().joined(separator: "-")
    .filter { !$0.isNumber && $0 != "." }
}

/// Reads the Index Store and returns rich per-file data including types,
/// members, references, and definitions. Also includes the type→file map
/// for backward compatibility with dependency resolution.
func readIndexStore(
  indexStorePath: String, sourceRoot: String?, appModule: String?
) throws -> IndexStoreResult {
  let store: IndexStore
  do {
    store = try IndexStore(path: indexStorePath)
  } catch {
    throw ValidationError("Failed to open index store at \(indexStorePath): \(error)")
  }

  let typeKinds: Set<SymbolKind> = [.struct, .class, .enum]
  let enclosingKinds = typeKinds.union([.protocol])
  let memberKinds: Set<SymbolKind> = [
    .instanceProperty, .classProperty, .staticProperty,
    .instanceMethod, .classMethod, .staticMethod,
    .constructor,
  ]
  let globalKinds: Set<SymbolKind> = [.function, .variable]
  let looseKinds = memberKinds.union(globalKinds).union([.typealias])

  var fileAccumulators: [String: FileAccumulator] = [:]
  var typeFileMap: [String: String] = [:]
  var getterPositions: [String: (line: Int, column: Int)] = [:]  // property USR → position
  var relations = TypeRelations()
  // USR → files that declare it, for what no type leads to: members of extensions, and functions,
  // variables and type aliases at the top level of a file.
  var looseDeclarations: [String: Set<String>] = [:]

  let units = currentUnits(
    in: store, indexStorePath: indexStorePath, sourceRoot: sourceRoot, appModule: appModule)
  for (unit, recordName) in units {
    let mainFile = unit.mainFile
    let recordReader: RecordReader
    do {
      recordReader = try RecordReader(indexStore: store, recordName: recordName)
    } catch {
      // Skip corrupted or missing records.
      continue
    }

    if fileAccumulators[mainFile] == nil {
      fileAccumulators[mainFile] = FileAccumulator(moduleName: unit.moduleName)
    }

    // swift-format-ignore: ReplaceForEachWithForLoop
    // RecordReader provides forEach but not Sequence conformance.
    recordReader.forEach { occurrence in
      let symbol = occurrence.symbol
      let name = symbol.name
      guard !name.isEmpty, !name.hasPrefix("$") else { return }

      // --- Nesting of types, and their extensions ---
      var isExtended = false
      if enclosingKinds.contains(symbol.kind) {
        // swift-format-ignore: ReplaceForEachWithForLoop
        occurrence.forEach { relatedSymbol, roles in
          if roles.contains(.childOf), occurrence.roles.contains(.definition) {
            relations.parents[symbol.usr] = relatedSymbol.usr
          }
          if roles.contains(.extendedBy) {
            relations.extendedTypes[relatedSymbol.usr] = symbol.usr
            isExtended = true
          }
        }
        relations.names[symbol.usr] = name

        let isDefined = occurrence.roles.contains(.definition)
        if isDefined {
          relations.definedTypes.insert(symbol.usr)
        }
        if isDefined || isExtended {
          relations.typeFiles[symbol.usr, default: []].insert(mainFile)
          if fileAccumulators[mainFile]?.moduleName == unit.moduleName {
            fileAccumulators[mainFile]?.typeUSRs.insert(symbol.usr)
          }
        }
      }

      // --- Type definitions ---
      if occurrence.roles.contains(.definition), typeKinds.contains(symbol.kind) {
        let usr = symbol.usr

        if fileAccumulators[mainFile]?.types[usr] == nil {
          fileAccumulators[mainFile]?.types[usr] = TypeBuilder(
            usr: usr,
            name: name,
            kind: symbolKindToTypeKind(symbol.kind),
            accessLevel: accessLevel(from: symbol.properties),
            line: Int32(occurrence.location.line),
            column: Int32(occurrence.location.column)
          )
        }

        // Track defined type names per file.
        fileAccumulators[mainFile]?.definedTypeNames.insert(name)

        // First definition wins for type → file map.
        if typeFileMap[name] == nil {
          typeFileMap[name] = mainFile
        }
      }

      // --- Member definitions ---
      let isGlobal = globalKinds.contains(symbol.kind)
      if occurrence.roles.contains(.definition), isGlobal || memberKinds.contains(symbol.kind) {
        let member = MemberBuilder(
          name: name,
          kind: symbolKindToMemberKind(symbol.kind),
          accessLevel: accessLevel(from: symbol.properties),
          line: Int32(occurrence.location.line),
          column: Int32(occurrence.location.column),
          usr: symbol.usr
        )

        // Find parent type via childOf relation and add member.
        // If the parent type was defined in another file (extension case),
        // create a placeholder TypeBuilder so the member isn't dropped.
        var hasParent = false
        // swift-format-ignore: ReplaceForEachWithForLoop
        occurrence.forEach { relatedSymbol, roles in
          if roles.contains(.childOf) {
            hasParent = true
            guard !isGlobal else { return }  // an accessor of a variable
            if fileAccumulators[mainFile]?.types[relatedSymbol.usr] == nil {
              fileAccumulators[mainFile]?.types[relatedSymbol.usr] = TypeBuilder(
                usr: relatedSymbol.usr,
                name: relatedSymbol.name,
                kind: symbolKindToTypeKind(relatedSymbol.kind),
                accessLevel: accessLevel(from: relatedSymbol.properties),
                line: 0, column: 0
              )
            }
            fileAccumulators[mainFile]?.types[relatedSymbol.usr]?.membersByUSR[member.usr] = member
          }
        }
        if isGlobal, !hasParent {
          fileAccumulators[mainFile]?.globalsByUSR[member.usr] = member
        }
      }

      // --- Declarations that no type leads to, and their uses ---
      if looseKinds.contains(symbol.kind) {
        if occurrence.roles.contains(.definition) {
          var isLoose = true
          // swift-format-ignore: ReplaceForEachWithForLoop
          occurrence.forEach { relatedSymbol, roles in
            if roles.contains(.childOf), relatedSymbol.kind != .extension { isLoose = false }
          }
          if isLoose {
            looseDeclarations[symbol.usr, default: []].insert(mainFile)
          }
        } else if fileAccumulators[mainFile]?.moduleName == unit.moduleName {
          // Not only references count. A type that gets a default implementation from an extension
          // of the protocol has an implicit occurrence of that member, without being a reference.
          fileAccumulators[mainFile]?.usedUSRs.insert(symbol.usr)
        }
      }

      // --- Accessor definitions ---
      if occurrence.roles.contains(.definition), symbol.subkind == .accessorGetter {
        // swift-format-ignore: ReplaceForEachWithForLoop
        occurrence.forEach { relatedSymbol, roles in
          if roles.contains(.accessorOf) {
            getterPositions[relatedSymbol.usr] = occurrence.location
          }
        }
      }

      // --- Type references ---
      // That of an extension to its type is not one of them, because its name can lead to another
      // type. TypeRelations.typeFiles has the right one.
      if occurrence.roles.contains(.reference), typeKinds.contains(symbol.kind), !isExtended {
        fileAccumulators[mainFile]?.referencedTypeNames.insert(name)
      }

      // --- Inheritance / conformance references ---
      // `: View` appears as a reference to View with a baseOf relation to the symbol that declares
      // it, which is either the type or an extension.
      if occurrence.roles.contains(.reference) {
        // swift-format-ignore: ReplaceForEachWithForLoop
        occurrence.forEach { relatedSymbol, roles in
          if roles.contains(.baseOf) {
            relations.inheritedTypes[relatedSymbol.usr, default: []].insert(name)
          }
        }
      }
    }
  }

  // Build output.
  let inheritedTypes = relations.inheritedTypesByType()
  let appModules = appModule.map { modules(importedBy: $0, in: units) }
  var files: [IndexFileData] = []

  func memberInfos(_ members: [String: MemberBuilder]) -> [IndexMemberInfo] {
    members.values
      .sorted(by: { $0.line < $1.line })
      .map { member in
        // Stored properties of an app built for previews have a getter, too. It is synthesized
        // at the name, or at a property wrapper or macro in front of it.
        let isComputed =
          getterPositions[member.usr].map {
            $0 > (Int(member.line), Int(member.column))
          } ?? false
        return IndexMemberInfo.with {
          $0.name = member.name
          $0.kind = MemberKind(rawValue: member.kind) ?? .unknown
          $0.accessLevel = member.accessLevel
          $0.line = member.line
          $0.column = member.column
          $0.isComputed = isComputed
          $0.usr = member.usr
        }
      }
  }

  for (filePath, acc) in fileAccumulators {
    var types: [IndexTypeInfo] = []

    for (_, builder) in acc.types.sorted(by: { $0.value.line < $1.value.line }) {
      types.append(
        IndexTypeInfo.with {
          $0.name = relations.qualifiedName(of: builder.usr) ?? builder.name
          $0.kind = TypeKind(rawValue: builder.kind) ?? .unknown
          $0.accessLevel = builder.accessLevel
          $0.inheritedTypes =
            inheritedTypes[relations.typeUSR(of: builder.usr), default: []].sorted()
          $0.members = memberInfos(builder.membersByUSR)
          $0.line = builder.line
          $0.column = builder.column
          $0.usr = builder.usr
        })
    }

    files.append(
      IndexFileData.with {
        $0.filePath = filePath
        $0.types = types
        $0.globals = memberInfos(acc.globalsByUSR)
        $0.referencedTypeNames = Array(acc.referencedTypeNames).sorted()
        $0.definedTypeNames = Array(acc.definedTypeNames).sorted()
        $0.moduleName = acc.moduleName
        // A type does not tell which of its extensions exist where the file is used. A declaration
        // that the file uses does.
        let typeFiles = relations.files(of: acc.typeUSRs).filter {
          guard let appModules, let module = fileAccumulators[$0]?.moduleName else { return true }
          return module == acc.moduleName || appModules.contains(module)
        }
        $0.relatedFiles =
          acc.usedUSRs
          .reduce(into: typeFiles) { $0.formUnion(looseDeclarations[$1, default: []]) }
          .subtracting([filePath]).sorted()
      })
  }

  // Sort files by path for deterministic output.
  files.sort { $0.filePath < $1.filePath }

  return IndexStoreResult.with {
    $0.files = files
    $0.typeFileMap = typeFileMap
  }
}

// MARK: - Conversion helpers

private func symbolKindToTypeKind(_ kind: SymbolKind) -> Int {
  if kind == .struct { return TypeKind.`struct`.rawValue }
  if kind == .class { return TypeKind.`class`.rawValue }
  if kind == .enum { return TypeKind.`enum`.rawValue }
  return TypeKind.unknown.rawValue
}

private func symbolKindToMemberKind(_ kind: SymbolKind) -> Int {
  if kind == .instanceProperty { return MemberKind.instanceProperty.rawValue }
  if kind == .instanceMethod { return MemberKind.instanceMethod.rawValue }
  if kind == .staticProperty || kind == .classProperty { return MemberKind.staticProperty.rawValue }
  if kind == .staticMethod || kind == .classMethod { return MemberKind.staticMethod.rawValue }
  if kind == .constructor { return MemberKind.constructor.rawValue }
  if kind == .function { return MemberKind.function.rawValue }
  if kind == .variable { return MemberKind.variable.rawValue }
  return MemberKind.unknown.rawValue
}

private func accessLevel(from properties: SymbolProperty) -> String {
  // NOTE: The Index Store SDK does not reliably populate access level
  // properties (rawValue is 0 for most symbols). The access level returned
  // here may be inaccurate — callers should not depend on it for critical
  // filtering decisions. The Go-side parser_swift.go supplements this with
  // parser-derived access levels from type_access_levels.
  if properties.contains(.swiftAccessControlPublic) { return "public" }
  if properties.contains(.swiftAccessControlPackage) { return "package" }
  if properties.contains(.swiftAccessControlInternal) { return "internal" }
  if properties.contains(.swiftAccessControlFileprivate) { return "fileprivate" }
  if properties.contains(.swiftAccessControlLessThanFileprivate) { return "private" }
  return "internal"  // Default access level in Swift
}
