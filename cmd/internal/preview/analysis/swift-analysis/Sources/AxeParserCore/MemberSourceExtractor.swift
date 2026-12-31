import SwiftSyntax

/// Extracts source text of type members (properties with accessor blocks, methods with bodies).
///
/// This extractor performs NO filtering — static members, inits, stored properties
/// without accessor blocks, etc. are all included if they have extractable bodies.
/// Filtering (instance-only, computed-only, non-init) is performed on the Go side
/// using Index Store semantic data.
///
/// Two exceptions where the extractor skips members due to thunk template constraints:
/// 1. Explicit get/set properties — `#sourceLocation` breaks Swift parser for accessor keywords
/// 2. Generic methods — `@_dynamicReplacement` does not support generic parameters
///
/// Declarations nested in a body (local functions, local types) are not members: they are
/// already part of the enclosing member's source, so bodies are never visited.
final class MemberSourceExtractor: SyntaxVisitor {
  let helper: SourceTextHelper

  private(set) var memberSources: [MemberSource] = []
  /// Byte ranges of body regions to exclude from skeleton hash.
  private(set) var bodyRanges: [Range<String.Index>] = []
  /// Parser-derived access levels for type declarations (qualified name → access level string).
  /// Only populated from type declarations (struct/class/enum/actor), not extensions.
  private(set) var typeAccessLevels: [String: String] = [:]

  /// An enclosing type or extension declaration.
  private struct Context {
    let typeName: String
    let attributes: [String]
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
    whereClause: GenericWhereClauseSyntax? = nil
  ) {
    contextStack.append(
      Context(
        typeName: typeName,
        attributes: Self.attributes(in: attributes, named: ["available"]),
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
  /// the type it extends, so the thunk has to repeat it.
  private var contextAttributes: String {
    contextStack.flatMap(\.attributes).joined(separator: " ")
  }

  /// Requirements of every enclosing constrained extension.
  private var contextRequirements: String {
    contextStack.compactMap(\.requirements).joined(separator: ", ")
  }

  override func visit(_ node: StructDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: StructDeclSyntax) { popContext() }

  override func visit(_ node: ClassDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ClassDeclSyntax) { popContext() }

  override func visit(_ node: EnumDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: EnumDeclSyntax) { popContext() }

  override func visit(_ node: ActorDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(node.name.text, attributes: node.attributes)
    recordAccessLevel(from: node.modifiers)
    return .visitChildren
  }
  override func visitPost(_ node: ActorDeclSyntax) { popContext() }

  override func visit(_ node: ExtensionDeclSyntax) -> SyntaxVisitorContinueKind {
    pushContext(
      node.extendedType.trimmedDescription,
      attributes: node.attributes,
      whereClause: node.genericWhereClause
    )
    return .visitChildren
  }
  override func visitPost(_ node: ExtensionDeclSyntax) { popContext() }

  // MARK: - Access Level Extraction

  /// Records the access level of the current type declaration.
  /// Only called for type declarations (struct/class/enum/actor), not extensions,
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

  // MARK: - Property Extraction

  override func visit(_ node: VariableDeclSyntax) -> SyntaxVisitorContinueKind {
    guard let typeName = currentTypeName else { return .skipChildren }

    for binding in node.bindings {
      guard let accessorBlock = binding.accessorBlock else { continue }

      // Skip explicit get/set properties: #sourceLocation directive breaks
      // Swift parser when wrapping accessor keywords.
      guard case .getter = accessorBlock.accessors else { continue }

      let propName = binding.pattern.trimmedDescription
      let typeExpr = binding.typeAnnotation?.type.trimmedDescription ?? "some View"

      let bodyRange = helper.innerBodyRange(of: accessorBlock)
      let bodySource = helper.extractLines(in: bodyRange)
      let bodyLine = helper.lineNumber(at: bodyRange.lowerBound)

      // Line number: use bindingSpecifier (var/let keyword) position for Index Store matching.
      let declLine = helper.lineNumber(at: node.bindingSpecifier.positionAfterSkippingLeadingTrivia)

      memberSources.append(
        MemberSource.with {
          $0.typeName = typeName
          $0.line = Int32(declLine)
          $0.kind = .property
          $0.name = propName
          $0.typeExpr = typeExpr
          $0.signature = ""
          $0.selector = ""
          $0.bodyLine = Int32(bodyLine)
          $0.source = bodySource
          $0.modifiers = Self.replacementModifiers(
            attributes: node.attributes, modifiers: node.modifiers)
          $0.contextAttributes = contextAttributes
          $0.contextRequirements = contextRequirements
        })

      bodyRanges.append(bodyRange)
    }

    return .skipChildren
  }

  // MARK: - Method Extraction

  override func visit(_ node: FunctionDeclSyntax) -> SyntaxVisitorContinueKind {
    guard let typeName = currentTypeName else { return .skipChildren }

    // Skip generic methods: @_dynamicReplacement does not support generic parameters.
    if node.genericParameterClause != nil {
      return .skipChildren
    }

    guard let body = node.body else { return .skipChildren }

    let funcName = node.name.text
    let selector = buildSelector(name: funcName, params: node.signature.parameterClause)
    let signature = buildSignature(node.signature, whereClause: node.genericWhereClause)

    let bodyRange = helper.innerBodyRange(of: body)
    let bodySource = helper.extractLines(in: bodyRange)
    let bodyLine = helper.lineNumber(at: bodyRange.lowerBound)

    // Line number: use funcKeyword position for Index Store matching.
    let declLine = helper.lineNumber(at: node.funcKeyword.positionAfterSkippingLeadingTrivia)

    memberSources.append(
      MemberSource.with {
        $0.typeName = typeName
        $0.line = Int32(declLine)
        $0.kind = .method
        $0.name = funcName
        $0.typeExpr = ""
        $0.signature = signature
        $0.selector = selector
        $0.bodyLine = Int32(bodyLine)
        $0.source = bodySource
        $0.modifiers = Self.replacementModifiers(
          attributes: node.attributes, modifiers: node.modifiers)
        $0.contextAttributes = contextAttributes
        $0.contextRequirements = contextRequirements
      })

    bodyRanges.append(bodyRange)

    return .skipChildren
  }

  // MARK: - Initializer Extraction

  override func visit(_ node: InitializerDeclSyntax) -> SyntaxVisitorContinueKind {
    guard let typeName = currentTypeName else { return .skipChildren }
    guard let body = node.body else { return .skipChildren }

    // Skip generic initializers: @_dynamicReplacement does not support generic parameters.
    if node.genericParameterClause != nil {
      return .skipChildren
    }

    let selector = buildSelector(name: "init", params: node.signature.parameterClause)
    let signature = buildInitSignature(node.signature)

    let bodyRange = helper.innerBodyRange(of: body)
    let bodySource = helper.extractLines(in: bodyRange)
    let bodyLine = helper.lineNumber(at: bodyRange.lowerBound)

    let declLine = helper.lineNumber(at: node.initKeyword.positionAfterSkippingLeadingTrivia)

    memberSources.append(
      MemberSource.with {
        $0.typeName = typeName
        $0.line = Int32(declLine)
        $0.kind = .method
        $0.name = "init"
        $0.typeExpr = ""
        $0.signature = signature
        $0.selector = selector
        $0.bodyLine = Int32(bodyLine)
        $0.source = bodySource
        $0.modifiers = Self.replacementModifiers(
          attributes: node.attributes, modifiers: node.modifiers)
        $0.contextAttributes = contextAttributes
        $0.contextRequirements = contextRequirements
      })

    bodyRanges.append(bodyRange)

    return .skipChildren
  }

  // MARK: - Other Bodies

  // These bodies are never extracted, but local declarations inside them must not be
  // mistaken for members of the enclosing type.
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
    "mutating", "nonmutating", "consuming", "borrowing", "__consuming",
  ]

  private static func replacementModifiers(
    attributes attributeList: AttributeListSyntax,
    modifiers: DeclModifierListSyntax
  ) -> String {
    let keywords = modifiers.map(\.name.text).filter(replacementModifierKeywords.contains)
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

  private func buildInitSignature(_ sig: FunctionSignatureSyntax) -> String {
    sig.parameterClause.trimmedDescription
  }
}
