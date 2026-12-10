import Foundation

/// A Swift value that can sit in a PostgREST filter, such as `eq("age", 18)`.
public protocol PostgrestFilterValue: Sendable {
    var postgrestString: String { get }
}

extension String: PostgrestFilterValue { public var postgrestString: String { self } }
extension Int: PostgrestFilterValue { public var postgrestString: String { String(self) } }
extension Int64: PostgrestFilterValue { public var postgrestString: String { String(self) } }
extension Double: PostgrestFilterValue { public var postgrestString: String { String(self) } }
extension Float: PostgrestFilterValue { public var postgrestString: String { String(self) } }
extension Bool: PostgrestFilterValue { public var postgrestString: String { self ? "true" : "false" } }
extension UUID: PostgrestFilterValue { public var postgrestString: String { uuidString.lowercased() } }
extension Date: PostgrestFilterValue { public var postgrestString: String { KilerstackJSON.formatDate(self) } }
extension JSONValue: PostgrestFilterValue {
    public var postgrestString: String {
        switch self {
        case .string(let s): return s
        case .null: return "null"
        case .bool(let b): return b ? "true" : "false"
        default: return description
        }
    }
}

enum Postgrest {
    /// Quote a value for a list such as `in.(a,b)` or `cs.{a,b}` when it holds special characters.
    static func listItem(_ s: String) -> String {
        let special = CharacterSet(charactersIn: ",()\"{}\\ :")
        guard s.rangeOfCharacter(from: special) != nil else { return s }
        let escaped = s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
        return "\"" + escaped + "\""
    }
}
