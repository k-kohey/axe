import SwiftSyntax

/// Extracts the computed instance properties and instance methods of all types.
///
/// The Go side matches them with the members the Index Store lists. That only works without
/// guessing when no such member is missing here, so the ones a thunk cannot replace are
/// reported too, as `unreplaceable`. Their code stays in the skeleton, like that of everything
/// that is not reported (static members, initializers, stored properties, ...).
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
    attributes: AttributeListSyntax,
    modifiers: DeclModifierListSyntax,
    whereClause: GenericWhereClauseSyntax? = nil
  ) {
    contextStack.append(
      Context(
        typeName: typeName,
        attributes: Self.attributes(in: attributes, named: ["available"]),
        isNonisolated: modifiers.contains { $0.name.tokenKind == .keyword(.nonisolated) },
        requirements: whereClause.map { Self.singleLine($0.requirements) }
      ))
  }

  private func popContext() {
    contextStack.removeLast()
  }

  /// Returns the fully qualified type name by joining all stack elements with ".".
  /// e.g. ["OuterView", "InnerView"] → "OuterView.InnerView"
  private var currentTypeName: String? {
    guard !contextStack.isEmpty else { return nil }
    return contextStack.map(\.typeName).joined(separator: ".")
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

  override func visit(_ node: StructDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes, modifiers: node.modifiers)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: StructDeclSyntax) { popContext() }

  override func visit(_ node: ClassDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes, modifiers: node.modifiers)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ClassDeclSyntax) { popContext() }

  override func visit(_ node: EnumDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes, modifiers: node.modifiers)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: EnumDeclSyntax) { popContext() }

  override func visit(_ node: ActorDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes, modifiers: node.modifiers)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ActorDeclSyntax) { popContext() }

  override func visit(_ node: ProtocolDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes, modifiers: node.modifiers)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ProtocolDeclSyntax) { popContext() }

  override func visit(_ node: ExtensionDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(
      node.extendedType.trimmedDescription,
      attributes: node.attributes,
      modifiers: node.modifiers,
      whereClause: node.genericWhereClause
    )
    return .visitChildren
  }
  override func visitPost(_ node: ExtensionDeclSyntax) { popContext() }

  // MARK: - Access Level Extraction

  /// Records the access level of the current type declaration.
  /// Only called for type declarations, not extensions,
  /// because extensions don't define a type's access level.
  private func recordAccessLevel(from modifiers: DeclModifierListSyntax) {
    guard let typeName = currentTypeName else { return }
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
    guard Self.declaresInstanceMember(node.modifiers) else { return .skipChildren }

    for binding in node.bindings {
      guard let accessorBlock = binding.accessorBlock, !Self.onlyObserves(accessorBlock) else {
        continue  // stored property
      }
      var body: Range<String.Index>?
      // Explicit accessors are not replaceable: the thunk puts a #sourceLocation directive in
      // front of the body, which the Swift parser does not accept before an accessor keyword.
      if case .getter = accessorBlock.accessors {
        body = helper.innerBodyRange(of: accessorBlock)
      }
      record(
        .property, name: binding.pattern.trimmedDescription, keyword: node.bindingSpecifier,
        attributes: node.attributes, modifiers: node.modifiers, body: body
      ) {
        $0.typeExpr = binding.typeAnnotation?.type.trimmedDescription ?? "some View"
      }
    }

    return .skipChildren
  }

  override func visit(_ node: FunctionDeclSyntax) -> SyntaxVisitorContinueKind {
    guard Self.declaresInstanceMember(node.modifiers) else { return .skipChildren }

    // @_dynamicReplacement does not support generic parameters, and protocol requirements have
    // no body.
    let body = node.genericParameterClause == nil ? node.body : nil
    record(
      .method, name: node.name.text, keyword: node.funcKeyword,
      attributes: node.attributes, modifiers: node.modifiers,
      body: body.map(helper.innerBodyRange(of:))
    ) {
      $0.signature = buildSignature(node.signature, whereClause: node.genericWhereClause)
      $0.selector = buildSelector(name: node.name.text, params: node.signature.parameterClause)
    }

    return .skipChildren
  }

  /// Adds a member of the current type. Without a `body` it is not replaceable.
  private func record(
    _ kind: MemberSourceKind,
    name: String,
    keyword: TokenSyntax,
    attributes: AttributeListSyntax,
    modifiers: DeclModifierListSyntax,
    body: Range<String.Index>?,
    describe: (inout MemberSource) -> Void
  ) {
    guard let typeName = currentTypeName else { return }

    var member = MemberSource()
    member.typeName = typeName
    member.kind = kind
    member.name = name
    // The Index Store has the line of the name, which is practically always the same.
    member.line = Int32(helper.lineNumber(at: keyword.positionAfterSkippingLeadingTrivia))
    member.modifiers = Self.replacementModifiers(attributes: attributes, modifiers: modifiers)
    member.contextAttributes = contextAttributes
    member.contextRequirements = contextRequirements
    describe(&member)
    if let body {
      member.bodyLine = Int32(helper.lineNumber(at: body.lowerBound))
      member.source = helper.extractLines(in: body)
      bodyRanges.append(body)
    } else {
      member.unreplaceable = true
    }
    memberSources.append(member)
  }

  private static func declaresInstanceMember(_ modifiers: DeclModifierListSyntax) -> Bool {
    !modifiers.contains { [.keyword(.static), .keyword(.class)].contains($0.name.tokenKind) }
  }

  /// Whether the block belongs to a stored property, as `willSet` and `didSet` do.
  private static func onlyObserves(_ block: AccessorBlockSyntax) -> Bool {
    guard case .accessors(let accessors) = block.accessors else { return false }
    return accessors.allSatisfy {
      [.keyword(.willSet), .keyword(.didSet)].contains($0.accessorSpecifier.tokenKind)
    }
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
  override func visit(_ node: SubscriptDeclSyntax) -> SyntaxVisitorContinueKind {
    .skipChildren
  }

  // MARK: - Helpers

  private func buildSelector(name: String, params: FunctionParameterClauseSyntax) -> String {
    let paramList = params.parameters
    if paramList.isEmpty {
      return "\(name)()"
    }
    var result = "\(name)("
    for param in paramList {
      let label = param.firstName.text
      result += "\(label):"
    }
    result += ")"
    return result
  }

  /// Attributes that are part of what `@_dynamicReplacement` matches, or that the body needs
  /// to compile. The rest is inferred from the replaced declaration (result builders, actor
  /// isolation) or is invalid on the thunk's private copy (`@objc`, `@inlinable`, macros).
  private static let replacementAttributes: Set<String> = ["available", "Sendable"]

  /// Modifiers that change the type of `self`. Everything else (access level, `override`,
  /// `final`, ...) does not apply to the replacement.
  private static let replacementModifierKeywords: Set<String> = [
    "mutating", "nonmutating", "consuming", "borrowing", "__consuming", "nonisolated",
  ]

  private static func replacementModifiers(
    attributes attributeList: AttributeListSyntax,
    modifiers: DeclModifierListSyntax
  ) -> String {
    // With their detail, as in nonisolated(nonsending).
    let keywords = modifiers.filter { replacementModifierKeywords.contains($0.name.text) }
      .map(singleLine)
    return (attributes(in: attributeList, named: replacementAttributes) + keywords)
      .joined(separator: " ")
  }

  private static func attributes(in list: AttributeListSyntax, named names: Set<String>)
    -> [String]
  {
    list.compactMap { element in
      guard case .attribute(let attribute) = element,
        names.contains(attribute.attributeName.trimmedDescription)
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
    _ sig: FunctionSignatureSyntax, whereClause: GenericWhereClauseSyntax?
  ) -> String {
    var result = sig.parameterClause.trimmedDescription
    if let effects = sig.effectSpecifiers {
      result += " \(effects.trimmedDescription)"
    }
    if let returnClause = sig.returnClause {
      result += " \(returnClause.trimmedDescription)"
    }
    if let whereClause {
      result += " \(whereClause.trimmedDescription)"
    }
    return result
  }
}
