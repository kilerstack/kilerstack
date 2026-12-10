import XCTest
@testable import Kilerstack

final class CoreTests: XCTestCase {
    func testJSONValueRoundTrip() throws {
        let v: JSONValue = ["a": 1, "b": [true, nil, 2.5, "x"], "c": ["d": "e"]]
        let data = try JSONEncoder().encode(v)
        let back = try JSONDecoder().decode(JSONValue.self, from: data)
        XCTAssertEqual(v, back)
        XCTAssertEqual(back["a"]?.intValue, 1)
        XCTAssertEqual(back["b"]?[3]?.stringValue, "x")
        XCTAssertEqual(back["c"]?["d"]?.stringValue, "e")
        XCTAssertTrue(back["b"]?[1]?.isNull ?? false)
    }

    func testJSONValueDecodesToType() throws {
        struct Todo: Decodable, Equatable { var id: Int; var title: String }
        let v: JSONValue = ["id": 3, "title": "milk"]
        XCTAssertEqual(try v.decode(Todo.self), Todo(id: 3, title: "milk"))
    }

    func testDatesParseWithAndWithoutFraction() throws {
        let a = KilerstackJSON.parseDate("2024-05-01T10:00:00.123456Z")
        let b = KilerstackJSON.parseDate("2024-05-01T10:00:00Z")
        XCTAssertNotNil(a)
        XCTAssertNotNil(b)
        XCTAssertEqual(KilerstackJSON.parseDate(KilerstackJSON.formatDate(b!)), b)
    }

    func testURLEncoding() {
        XCTAssertEqual(URLEncoding.query("a+b c&d"), "a%2Bb%20c%26d")
        XCTAssertEqual(URLEncoding.query("in.(1,2)"), "in.(1,2)")
        XCTAssertEqual(URLEncoding.path("folder one/ü.png"), "folder%20one/%C3%BC.png")
    }

    func testClientRejectsBadURL() {
        XCTAssertThrowsError(try KilerstackClient(url: "not a url", key: "k"))
        XCTAssertThrowsError(try KilerstackClient(url: "ftp://host", key: "k"))
        XCTAssertNoThrow(try KilerstackClient(url: "https://abc.base.example.com/", key: "k"))
    }

    func testStorageKeyPerProject() {
        XCTAssertEqual(KilerstackClient.storageKey(for: URL(string: "http://localhost:8000/p/abc123")!), "kilerstack.auth.abc123")
        XCTAssertEqual(KilerstackClient.storageKey(for: URL(string: "https://abc.base.example.com")!), "kilerstack.auth.abc")
    }

    func testEveryRequestCarriesApikeyAndBearer() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(200, json: "[]") }
        let client = try makeClient(mock)
        _ = try await client.from("t").select().execute()
        XCTAssertEqual(mock.last.header("apikey"), testKey)
        XCTAssertEqual(mock.last.header("Authorization"), "Bearer \(testKey)")
        XCTAssertTrue(mock.last.header("X-Client-Info")?.hasPrefix("kilerstack-swift/") ?? false)
    }

    func testMemoryStorage() {
        let s = MemorySessionStorage()
        s.set("k", Data("v".utf8))
        XCTAssertEqual(s.get("k"), Data("v".utf8))
        s.remove("k")
        XCTAssertNil(s.get("k"))
    }
}
