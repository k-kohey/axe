import SwiftSyntax

/// Extracts the computed properties, methods and subscripts of all types, and the functions and
/// computed variables at the top level of the file. All of them are called members here.
///
/// The Go side matches them with the members the Index Store lists. That only works without
/// guessing when no such member is missing here, so the ones a thunk cannot replace are
/// reported too, as `unreplaceable`. Their code stays in the skeleton, like that of everything
/// that is not reported:
/// - Initializers. swiftc can replace them, but outside of the module it does not know the default
///   values of the stored properties. The thunk would have to assign all of them, in a different
///   way for every kind of property wrapper.
/// - Stored properties with observers. swiftc can crash on their replacement with the flags of a
///   thunk. Without those flags it accepts one for a @Published property that has no effect.
///
/// Some other replacements do not compile, although nothing here shows it. swiftc cannot tell some
/// overloads apart, for example if their parameters have different classes as their type. The Go
/// side leaves those members out after an error.
///
/// Declarations nested in a body (local functions, local types) are not members: they are
/// already part of the enclosing member's source, so bodies are never visited.
final class MemberSourceExtractor: SyntaxVisitor {
  let helper: SourceTextHelper

  private(set) var memberSources: [MemberSource] = []
  /// Byte ranges of body regions to exclude from skeleton hash.
  private(set) var bodyRanges: [Range<String.Index>] = []
  /// Parser-derived access levels for type declarations (qualified name → access level string).
  /// Only populated from type declarations, not extensions.
  private(set) var typeAccessLevels: [String: String] = [:]

  /// An enclosing type or extension declaration.
  private struct Context {
    let typeName: String
    let attributes: [String]
    let isNonisolated: Bool
    let requirements: String?
    let nestedTypes: Set<String>
  }

  /// The code of a member or of one of its accessors.
  private struct Body {
    var accessor = ""
    let range: Range<String.Index>
    let rightBrace: TokenSyntax
  }

  /// Stack of enclosing type/extension declarations. The top element is the direct parent.
  private var contextStack: [Context] = []

  init(helper: SourceTextHelper) {
    self.helper = helper
    super.init(viewMode: .sourceAccurate)
  }

  // MARK: - Type Context Tracking

  private func pushContext(
    _ typeName: String,
    of node: some DeclGroupSyntax,
    whereClause: GenericWhereClauseSyntax? = nil
  ) {
    contextStack.append(
      Context(
        typeName: typeName,
        attributes: Self.attributes(in: node.attributes) { $0 == "available" },
        isNonisolated: node.modifiers.contains { $0.name.tokenKind == .keyword(.nonisolated) },
        requirements: whereClause.map { Self.singleLine($0.requirements) },
        nestedTypes: Self.nestedTypes(in: node)
      ))
  }

  private func popContext() {
    contextStack.removeLast()
  }

  /// Returns the fully qualified type name by joining all stack elements with ".".
  /// e.g. ["OuterView", "InnerView"] → "OuterView.InnerView". It is empty at the top level.
  private var currentTypeName: String {
    contextStack.map(\.typeName).joined(separator: ".")
  }

  /// Availability of every enclosing declaration. An extension does not inherit it from
  /// the type it extends, so the thunk has to repeat it. `nonisolated` only applies to the
  /// members of the declaration itself.
  private var contextAttributes: String {
    let isolation = contextStack.last?.isNonisolated == true ? ["nonisolated"] : []
    return (contextStack.flatMap(\.attributes) + isolation).joined(separator: " ")
  }

  /// Requirements of every enclosing constrained extension.
  private var contextRequirements: String {
    contextStack.compactMap(\.requirements).joined(separator: ", ")
  }

  private static func nestedTypes(in node: some DeclGroupSyntax) -> Set<String> {
    Set(
      node.memberBlock.members.compactMap { member in
        guard
          member.decl.isProtocol((any DeclGroupSyntax).self)
            || member.decl.is(TypeAliasDeclSyntax.self)
        else { return nil }
        return member.decl.asProtocol((any NamedDeclSyntax).self)?.name.text
      })
  }

  /// Whether `node` uses the name of a type that is only in scope because of where the current type
  /// is declared. The thunk extends `Outer.Inner` at the top level, where `Inner` and the other
  /// types in `Outer` are unknown, or are those of another module.
  private func usesEnclosingScope(_ node: some SyntaxProtocol) -> Bool {
    let names = contextStack.dropLast().reduce(into: Set()) { $0.formUnion($1.nestedTypes) }
    return !names.isEmpty
      && node.tokens(viewMode: .sourceAccurate).contains {
        // After a period or a module, the name is looked up there.
        let previous = $0.previousToken(viewMode: .sourceAccurate)?.tokenKind
        return names.contains($0.text) && previous != .period && previous != .colonColon
      }
  }

  override func visit(_ node: StructDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, of: node)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: StructDeclSyntax) { popContext() }

  override func visit(_ node: ClassDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, of: node)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ClassDeclSyntax) { popContext() }

  override func visit(_ node: EnumDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, of: node)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: EnumDeclSyntax) { popContext() }

  override func visit(_ node: ActorDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, of: node)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ActorDeclSyntax) { popContext() }

  override func visit(_ node: ProtocolDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, of: node)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ProtocolDeclSyntax) { popContext() }

  override func visit(_ node: ExtensionDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(
      node.extendedType.trimmedDescription, of: node, whereClause: node.genericWhereClause)
    return .visitChildren
  }
  override func visitPost(_ node: ExtensionDeclSyntax) { popContext() }

  // MARK: - Access Level Extraction

  /// Records the access level of the current type declaration.
  /// Only called for type declarations, not extensions,
  /// because extensions don't define a type's access level.
  private func recordAccessLevel(from modifiers: DeclModifierListSyntax) {
    let typeName = currentTypeName
    // First declaration wins (avoid overwriting with extension-merged duplicates).
    if typeAccessLevels[typeName] == nil {
      typeAccessLevels[typeName] = extractAccessLevel(from: modifiers)
    }
  }

  /// Extracts the access level keyword from a modifier list.
  /// Returns "internal" (Swift default) if no explicit access modifier is present.
  private func extractAccessLevel(from modifiers: DeclModifierListSyntax) -> String {
    for modifier in modifiers {
      switch modifier.name.tokenKind {
      case .keyword(.open): return "open"
      case .keyword(.public): return "public"
      case .keyword(.package): return "package"
      case .keyword(.internal): return "internal"
      case .keyword(.fileprivate): return "fileprivate"
      case .keyword(.private): return "private"
      default: continue
      }
    }
    return "internal"
  }

  // MARK: - Member Extraction

  override func visit(_ node: VariableDeclSyntax) -> SyntaxVisitorContinueKind {
    for binding in node.bindings {
      guard let accessorBlock = binding.accessorBlock, !Self.onlyObserves(accessorBlock) else {
        continue  // stored property
      }
      let type = binding.typeAnnotation?.type
      record(
        .property, name: binding.pattern.trimmedDescription, of: node,
        keyword: node.bindingSpecifier, result: type, bodies: bodies(of: accessorBlock)
      ) {
        $0.typeExpr = type?.trimmedDescription ?? "some View"
      }
    }

    return .skipChildren
  }

  override func visit(_ node: FunctionDeclSyntax) -> SyntaxVisitorContinueKind {
    var bodies: [Body] = []
    if let body = node.body, Self.isIdentifier(node.name) {
      bodies = [Body(range: helper.innerBodyRange(of: body), rightBrace: body.rightBrace)]
    }
    record(
      .method, name: node.name.text, of: node, keyword: node.funcKeyword,
      result: node.signature.returnClause?.type, isGeneric: node.genericParameterClause != nil,
      bodies: bodies
    ) {
      $0.signature = buildSignature(
        generics: node.genericParameterClause, parameters: node.signature.parameterClause,
        effects: node.signature.effectSpecifiers, result: node.signature.returnClause,
        whereClause: node.genericWhereClause)
      $0.selector = Self.selector(
        node.name.text, labels: node.signature.parameterClause.parameters.map(\.firstName.text))
    }

    return .skipChildren
  }

  override func visit(_ node: SubscriptDeclSyntax) -> SyntaxVisitorContinueKind {
    // Unlike other members, a subscript has no name that could tell its replacement apart. The
    // label of the first parameter has to do that.
    let parameters = node.parameterClause.parameters
    var renamed = node.parameterClause
    if let first = parameters.first {
      renamed.parameters[parameters.startIndex] = Self.relabeled(first)
    }
    record(
      .subscript, name: node.subscriptKeyword.text, of: node, keyword: node.subscriptKeyword,
      result: node.returnClause.type, isGeneric: node.genericParameterClause != nil,
      bodies: parameters.isEmpty ? [] : node.accessorBlock.map(bodies(of:)) ?? []
    ) {
      $0.signature = buildSignature(
        generics: node.genericParameterClause, parameters: renamed, effects: nil,
        result: node.returnClause, whereClause: node.genericWhereClause)
      $0.selector = Self.selector(
        node.subscriptKeyword.text,
        labels: parameters.map { $0.secondName == nil ? "_" : $0.firstName.text })
    }

    return .skipChildren
  }

  /// Adds a member of the current type or of the top level. Without `bodies` it is not replaceable.
  private func record(
    _ kind: MemberSourceKind,
    name: String,
    of node: some WithAttributesSyntax & WithModifiersSyntax,
    keyword: TokenSyntax,
    result: TypeSyntax?,
    isGeneric: Bool = false,
    bodies: [Body],
    describe: (inout MemberSource) -> Void
  ) {
    var member = MemberSource()
    member.typeName = currentTypeName
    member.kind = kind
    member.name = name
    member.isStatic = Self.isStatic(node.modifiers)
    // The Index Store has the line of the name, which is practically always the same.
    member.line = Int32(helper.lineNumber(at: keyword.positionAfterSkippingLeadingTrivia))
    member.modifiers = replacementModifiers(
      attributes: node.attributes, modifiers: node.modifiers)
    member.contextAttributes = contextAttributes
    member.contextRequirements = contextRequirements
    describe(&member)

    let isDynamic =
      Self.attributes(in: node.attributes, where: Self.nonDynamicAttributes.contains).isEmpty
    let hasUsableResult = Self.canReplace(
      result: result, of: kind, isGeneric: isGeneric,
      isInstanceMember: !member.isStatic && !contextStack.isEmpty)
    if isDynamic && !bodies.isEmpty && hasUsableResult && !usesEnclosingScope(node) {
      bodyRanges += bodies.map(\.range)
      member.bodies = bodies.map { body in
        .with {
          $0.accessor = body.accessor
          $0.line = Int32(helper.lineNumber(at: body.range.lowerBound))
          $0.source = helper.extractLines(in: body.range)
          $0.endLine = Int32(
            helper.lineNumber(at: body.rightBrace.positionAfterSkippingLeadingTrivia))
        }
      }
    } else {
      member.unreplaceable = true
    }
    memberSources.append(member)
  }

  /// Whether a replacement with this result type works. swiftc reports only some of the problems:
  /// - It drops the replacement of a property or subscript with an opaque type inside of another one,
  ///   such as `Group<some View>`. Only tuples and optionals of opaque types work.
  /// - It does not find a generic subscript with an opaque type.
  /// - Code outside of the thunk crashes if the type that `some` hides changes. swiftc prevents that
  ///   for `some View` only, by using AnyView. The risk is accepted for properties and methods that
  ///   are not generic: most of their callers are in the same file and so in the thunk, and it is
  ///   worth a lot to hot-reload a toolbar. Other members are often there for other files.
  private static func canReplace(
    result: TypeSyntax?, of kind: MemberSourceKind, isGeneric: Bool, isInstanceMember: Bool
  ) -> Bool {
    guard let result, containsOpaqueType(result) else { return true }
    if kind != .subscript && !isGeneric && isInstanceMember { return isOpaqueOutside(result) }
    return !(kind == .subscript && isGeneric)
      && ["some View", "some SwiftUI.View", "some SwiftUI::View"].contains(singleLine(result))
  }

  private static func containsOpaqueType(_ type: TypeSyntax) -> Bool {
    type.tokens(viewMode: .sourceAccurate).contains { $0.tokenKind == .keyword(.some) }
  }

  /// Whether all opaque types in `type` are `type` itself or in a tuple or optional.
  private static func isOpaqueOutside(_ type: TypeSyntax) -> Bool {
    if let tuple = type.as(TupleTypeSyntax.self) {
      return tuple.elements.allSatisfy { isOpaqueOutside($0.type) }
    }
    if let optional = type.as(OptionalTypeSyntax.self) {
      return isOpaqueOutside(optional.wrappedType)
    }
    if let type = type.as(SomeOrAnyTypeSyntax.self) {
      return !containsOpaqueType(type.constraint)
    }
    return !containsOpaqueType(type)
  }

  private static func isStatic(_ modifiers: DeclModifierListSyntax) -> Bool {
    modifiers.contains { [.keyword(.static), .keyword(.class)].contains($0.name.tokenKind) }
  }

  /// Returns nothing if the property or subscript has an accessor that a thunk cannot replace.
  private func bodies(of block: AccessorBlockSyntax) -> [Body] {
    guard case .accessors(let accessors) = block.accessors else {
      return [Body(range: helper.innerBodyRange(of: block), rightBrace: block.rightBrace)]
    }
    var bodies: [Body] = []
    for accessor in accessors {
      guard
        [.keyword(.get), .keyword(.set)].contains(accessor.accessorSpecifier.tokenKind),
        accessor.attributes.isEmpty, let body = accessor.body
      else { return [] }
      bodies.append(
        Body(
          accessor: Self.singleLine(accessor.with(\.body, nil)),
          range: helper.innerBodyRange(of: body),
          rightBrace: body.rightBrace))
    }
    return bodies
  }

  /// Whether the block belongs to a stored property, as `willSet` and `didSet` do.
  private static func onlyObserves(_ block: AccessorBlockSyntax) -> Bool {
    guard case .accessors(let accessors) = block.accessors else { return false }
    return accessors.allSatisfy {
      [.keyword(.willSet), .keyword(.didSet)].contains($0.accessorSpecifier.tokenKind)
    }
  }

  /// Whether the name is not that of an operator, which cannot be extended to a new name.
  private static func isIdentifier(_ name: TokenSyntax) -> Bool {
    name.text.first.map { $0.isLetter || $0 == "_" || $0 == "`" } ?? false
  }

  // MARK: - Other Bodies

  // These bodies are never extracted, but local declarations inside them must not be
  // mistaken for members of the enclosing type.
  override func visit(_ node: InitializerDeclSyntax) -> SyntaxVisitorContinueKind {
    .skipChildren
  }
  override func visit(_ node: DeinitializerDeclSyntax) -> SyntaxVisitorContinueKind {
    .skipChildren
  }
  override func visit(_ node: ClosureExprSyntax) -> SyntaxVisitorContinueKind {
    .skipChildren  // that of a #Preview
  }
  override func visit(_ node: CodeBlockSyntax) -> SyntaxVisitorContinueKind {
    .skipChildren  // that of a statement in main.swift
  }

  // MARK: - Helpers

  private static func selector(_ name: String, labels: [String]) -> String {
    "\(name)(\(labels.map { $0 + ":" }.joined()))"
  }

  /// Returns the parameter of a subscript with a label that no other subscript has.
  private static func relabeled(_ parameter: FunctionParameterSyntax) -> FunctionParameterSyntax {
    let prefix = "__preview__"
    let first = parameter.firstName
    guard let second = parameter.secondName else {
      // The only name is not a label, unlike that of a method.
      return
        parameter
        .with(\.firstName, .identifier(prefix, leadingTrivia: first.leadingTrivia))
        .with(\.secondName, first.with(\.leadingTrivia, .space))
    }
    let label = first.tokenKind == .wildcard ? "" : first.text.filter { $0 != "`" }
    return
      parameter
      .with(\.firstName, .identifier(prefix + label, leadingTrivia: first.leadingTrivia))
      .with(\.secondName, second.with(\.leadingTrivia, .space))
  }

  /// Attributes of declarations that swiftc does not make replaceable.
  private static let nonDynamicAttributes: Set<String> = [
    "inlinable", "_transparent", "_cdecl", "c",
  ]

  /// Attributes that are part of what `@_dynamicReplacement` matches, or that the body needs
  /// to compile. The rest is inferred from the replaced declaration (result builders, actor
  /// isolation) or is invalid on the thunk's private copy (`@objc`, macros).
  private static let replacementAttributes: Set<String> = ["available", "Sendable"]

  /// Modifiers that change what `self` is. Everything else (access level, `override`,
  /// `final`, ...) does not apply to the replacement.
  private static let replacementModifierKeywords: Set<String> = [
    "mutating", "nonmutating", "consuming", "borrowing", "__consuming", "nonisolated",
    "static", "class",
  ]

  private func replacementModifiers(
    attributes attributeList: AttributeListSyntax,
    modifiers: DeclModifierListSyntax
  ) -> String {
    let isTopLevel = contextStack.isEmpty
    let attributes = Self.attributes(in: attributeList) { name in
      // swiftc does not infer result builders at the top level. Their names start with a capital
      // letter, unlike those of the attributes that are part of the language.
      Self.replacementAttributes.contains(name) || isTopLevel && name.first?.isUppercase == true
    }
    // With their detail, as in nonisolated(nonsending).
    let keywords = modifiers.filter { Self.replacementModifierKeywords.contains($0.name.text) }
      .map(Self.singleLine)
    return (attributes + keywords).joined(separator: " ")
  }

  private static func attributes(
    in list: AttributeListSyntax, where isIncluded: (String) -> Bool
  ) -> [String] {
    list.compactMap { element in
      guard case .attribute(let attribute) = element,
        isIncluded(attribute.attributeName.trimmedDescription)
      else { return nil }
      return singleLine(attribute)
    }
  }

  /// Source text of `node` on one line, without comments. Thunks emit these fragments in
  /// front of a declaration, where a line break would shift the lines the compiler reports.
  private static func singleLine(_ node: some SyntaxProtocol) -> String {
    let tokens = Array(node.tokens(viewMode: .sourceAccurate))
    var text = ""
    for (token, next) in zip(tokens, tokens.dropFirst()) {
      text += token.text
      let isSeparated = !token.trailingTrivia.isEmpty || !next.leadingTrivia.isEmpty
      let isInsideParen = token.tokenKind == .leftParen || next.tokenKind == .rightParen
      if isSeparated && !isInsideParen { text += " " }
    }
    return text + (tokens.last?.text ?? "")
  }

  private func buildSignature(
    generics: GenericParameterClauseSyntax?,
    parameters: FunctionParameterClauseSyntax,
    effects: FunctionEffectSpecifiersSyntax?,
    result: ReturnClauseSyntax?,
    whereClause: GenericWhereClauseSyntax?
  ) -> String {
    let head = (generics?.trimmedDescription ?? "") + parameters.trimmedDescription
    let rest = [
      effects?.trimmedDescription, result?.trimmedDescription, whereClause?.trimmedDescription,
    ]
    return ([head] + rest.compactMap { $0 }).joined(separator: " ")
  }
}
